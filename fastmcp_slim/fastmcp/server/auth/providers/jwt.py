"""TokenVerifier implementations for FastMCP."""

from __future__ import annotations

import contextlib
import json
import math
import time
from collections.abc import Sequence
from dataclasses import dataclass
from typing import Any, Literal, TypeAlias, cast

import anyio
import httpx2
from cryptography.hazmat.primitives import serialization
from cryptography.hazmat.primitives.asymmetric import rsa
from joserfc import jwk, jwt
from joserfc.errors import JoseError
from joserfc.jws import JWSRegistry
from joserfc.registry import JWS_HEADER_REGISTRY
from pydantic import AnyHttpUrl, SecretStr
from typing_extensions import TypedDict

from fastmcp.server.auth import AccessToken, TokenVerifier
from fastmcp.server.auth.middleware import record_underscoped_token_rejection
from fastmcp.server.auth.ssrf import SSRFError, SSRFFetchError, ssrf_safe_fetch
from fastmcp.utilities.auth import decode_jwt_header, parse_scopes
from fastmcp.utilities.logging import get_logger

logger = get_logger(__name__)

JWKKeyData: TypeAlias = dict[str, str | list[str]]
SUPPORTED_JWS_HEADER_FIELDS = frozenset(JWS_HEADER_REGISTRY)

# Tolerance for `nbf`, so a token minted by an issuer whose clock runs slightly
# ahead is not rejected the moment it is issued.
_NBF_CLOCK_SKEW_SECONDS = 30


def _key_type_for_algorithm(algorithm: str) -> Literal["oct", "RSA", "EC", "OKP"]:
    if algorithm.startswith("HS"):
        return "oct"
    if algorithm.startswith(("RS", "PS")):
        return "RSA"
    if algorithm.startswith("ES"):
        return "EC"
    if algorithm in {"EdDSA", "Ed25519", "Ed448"}:
        return "OKP"
    raise ValueError(f"Unsupported algorithm: {algorithm}.")


def _import_key_for_algorithm(key: str | bytes | JWKKeyData, algorithm: str):
    return jwk.import_key(key, _key_type_for_algorithm(algorithm))


def _jwk_to_pem(key_data: JWKKeyData) -> str:
    key_type = key_data.get("kty")
    if key_type == "RSA":
        return jwk.import_key(key_data, "RSA").as_pem().decode("utf-8")
    if key_type == "EC":
        return jwk.import_key(key_data, "EC").as_pem().decode("utf-8")
    if key_type == "OKP":
        return jwk.import_key(key_data, "OKP").as_pem().decode("utf-8")
    raise ValueError(f"Unsupported JWK key type: {key_type!r}")


def _has_unsupported_critical_headers(header: dict[str, Any]) -> bool:
    crit = header.get("crit")
    if crit is None:
        return False
    if not isinstance(crit, list):
        return True

    return any(
        not isinstance(header_name, str)
        or header_name not in header
        or header_name not in SUPPORTED_JWS_HEADER_FIELDS
        for header_name in crit
    )


class JWKData(TypedDict, total=False):
    """JSON Web Key data structure."""

    kty: str  # Key type (e.g., "RSA") - required
    kid: str  # Key ID (optional but recommended)
    use: str  # Usage (e.g., "sig")
    alg: str  # Algorithm (e.g., "RS256")
    n: str  # Modulus (for RSA keys)
    e: str  # Exponent (for RSA keys)
    crv: str  # Curve name (for EC and OKP keys)
    x: str  # Public key coordinate (for EC and OKP keys)
    x5c: list[str]  # X.509 certificate chain (for JWKs)
    x5t: str  # X.509 certificate thumbprint (for JWKs)


class JWKSData(TypedDict):
    """JSON Web Key Set data structure."""

    keys: list[JWKData]


@dataclass(frozen=True, kw_only=True, repr=False)
class RSAKeyPair:
    """RSA key pair for JWT testing."""

    private_key: SecretStr
    public_key: str

    @classmethod
    def generate(cls) -> RSAKeyPair:
        """
        Generate an RSA key pair for testing.

        Returns:
            RSAKeyPair: Generated key pair
        """
        # Generate private key
        private_key = rsa.generate_private_key(
            public_exponent=65537,
            key_size=2048,
        )

        # Serialize private key to PEM format
        private_pem = private_key.private_bytes(
            encoding=serialization.Encoding.PEM,
            format=serialization.PrivateFormat.PKCS8,
            encryption_algorithm=serialization.NoEncryption(),
        ).decode("utf-8")

        # Serialize public key to PEM format
        public_pem = (
            private_key.public_key()
            .public_bytes(
                encoding=serialization.Encoding.PEM,
                format=serialization.PublicFormat.SubjectPublicKeyInfo,
            )
            .decode("utf-8")
        )

        return cls(
            private_key=SecretStr(private_pem),
            public_key=public_pem,
        )

    def create_token(
        self,
        subject: str = "fastmcp-user",
        issuer: str = "https://fastmcp.example.com",
        audience: str | list[str] | None = None,
        scopes: list[str] | None = None,
        expires_in_seconds: int = 3600,
        additional_claims: dict[str, Any] | None = None,
        kid: str | None = None,
    ) -> str:
        """
        Generate a test JWT token for testing purposes.

        Args:
            subject: Subject claim (usually user ID)
            issuer: Issuer claim
            audience: Audience claim - can be a string or list of strings (optional)
            scopes: List of scopes to include
            expires_in_seconds: Token expiration time in seconds
            additional_claims: Any additional claims to include
            kid: Key ID to include in header
        """
        # Create header
        header = {"alg": "RS256"}
        if kid:
            header["kid"] = kid

        # Create payload
        payload: dict[str, str | int | list[str]] = {
            "sub": subject,
            "iss": issuer,
            "iat": int(time.time()),
            "exp": int(time.time()) + expires_in_seconds,
        }

        if audience:
            payload["aud"] = audience

        if scopes:
            payload["scope"] = " ".join(scopes)

        if additional_claims:
            payload.update(additional_claims)

        # Create JWT
        signing_key = _import_key_for_algorithm(
            self.private_key.get_secret_value(), "RS256"
        )
        token = jwt.encode(header, payload, signing_key, algorithms=["RS256"])

        return token


def _looks_like_pem_public_key(key: str | bytes) -> bool:
    """Return True when key text appears to be PEM-encoded asymmetric key material."""
    if isinstance(key, bytes):
        key = key.decode("utf-8", errors="replace")
    key_text = key.strip()
    pem_markers = (
        "-----BEGIN PUBLIC KEY-----",
        "-----BEGIN RSA PUBLIC KEY-----",
        "-----BEGIN EC PUBLIC KEY-----",
        "-----BEGIN CERTIFICATE-----",
    )
    return any(marker in key_text for marker in pem_markers)


class JWTVerifier(TokenVerifier):
    """
    JWT token verifier supporting asymmetric (RSA/ECDSA/EdDSA) and symmetric (HMAC) algorithms.

    This verifier validates JWT tokens using various signing algorithms:
    - **Asymmetric algorithms** (RS256/384/512, ES256/384/512, PS256/384/512,
      Ed25519, Ed448, and legacy EdDSA):
      Uses public/private key pairs. Ideal for external clients and services where
      only the authorization server has the private key.
    - **Symmetric algorithms** (HS256/384/512): Uses a shared secret for both
      signing and verification. Perfect for internal microservices and trusted
      environments where the secret can be securely shared.

    Use this when:
    - You have JWT tokens issued by an external service (asymmetric)
    - You need JWKS support for automatic key rotation (asymmetric)
    - You have internal microservices sharing a secret key (symmetric)
    - Your tokens contain standard OAuth scopes and claims
    """

    def __init__(
        self,
        *,
        public_key: str | bytes | None = None,
        jwks_uri: str | None = None,
        issuer: str | list[str] | None = None,
        audience: str | list[str] | None = None,
        algorithm: str | None = None,
        algorithms: Sequence[str] | None = None,
        required_scopes: list[str] | None = None,
        base_url: AnyHttpUrl | str | None = None,
        ssrf_safe: bool = False,
        http_client: httpx2.AsyncClient | None = None,
        jwks_refresh_interval: float = 30.0,
    ):
        """
        Initialize a JWTVerifier configured to validate JWTs using either a static key or a JWKS endpoint.

        Parameters:
            public_key: PEM-encoded public key for asymmetric algorithms or shared secret for symmetric algorithms.
            jwks_uri: URI to fetch a JSON Web Key Set; used when verifying tokens with remote JWKS.
            issuer: Expected issuer claim value or list of allowed issuer values.
            audience: Expected audience claim value or list of allowed audience values.
            algorithm: A single JWT signing algorithm to accept. Defaults to
                "RS256" when neither algorithm nor algorithms is provided.
            algorithms: Non-empty allowlist of JWT signing algorithms, instead of
                algorithm. Supported: HS256/384/512, RS256/384/512, ES256/384/512,
                PS256/384/512, Ed25519, Ed448, and legacy EdDSA. HMAC algorithms
                require a static shared secret and cannot be mixed with asymmetric algorithms.
            required_scopes: Scopes that must be present in validated tokens.
            base_url: Base URL passed to the parent TokenVerifier.
            ssrf_safe: If True, JWKS fetches use SSRF protection (HTTPS-only,
                public IPs, DNS pinning). Enable when the JWKS URI comes from
                untrusted input (e.g. CIMD documents). Defaults to False so
                operator-configured JWKS URIs (including localhost) work normally.
            http_client: Optional httpx2.AsyncClient for connection pooling. When provided,
                the client is reused for JWKS fetches and the caller is responsible for
                its lifecycle. When None (default), a fresh client is created per fetch.
                Cannot be used with ssrf_safe=True.
            jwks_refresh_interval: Minimum seconds between JWKS refresh attempts,
                including failed attempts. Defaults to 30. Set to zero to refresh
                on every cache miss. Known keys remain usable for the cache TTL.

        Raises:
            ValueError: If neither or both of `public_key` and `jwks_uri` are provided,
                if the algorithm configuration is invalid, if `http_client` is provided with
                `ssrf_safe=True`, or if `jwks_refresh_interval` is negative or non-finite.
        """
        if not public_key and not jwks_uri:
            raise ValueError("Either public_key or jwks_uri must be provided")

        if public_key and jwks_uri:
            raise ValueError("Provide either public_key or jwks_uri, not both")

        # Only enforce ssrf_safe/http_client exclusivity when JWKS fetching is used
        if jwks_uri and ssrf_safe and http_client is not None:
            raise ValueError(
                "http_client cannot be used with ssrf_safe=True; "
                "SSRF-safe mode requires its own hardened transport"
            )

        if algorithm is not None and algorithms is not None:
            raise ValueError("Provide either algorithm or algorithms, not both")
        allowed_algorithms = (
            (algorithm or "RS256",) if algorithms is None else tuple(algorithms)
        )
        if not allowed_algorithms:
            raise ValueError("algorithms must contain at least one algorithm")

        supported_algorithms = {
            "HS256",
            "HS384",
            "HS512",
            "RS256",
            "RS384",
            "RS512",
            "ES256",
            "ES384",
            "ES512",
            "PS256",
            "PS384",
            "PS512",
            "EdDSA",
            "Ed25519",
            "Ed448",
        }
        for allowed_algorithm in allowed_algorithms:
            if allowed_algorithm not in supported_algorithms:
                raise ValueError(f"Unsupported algorithm: {allowed_algorithm}.")

        key_types = {_key_type_for_algorithm(alg) for alg in allowed_algorithms}
        if "oct" in key_types:
            if jwks_uri:
                raise ValueError(
                    "Symmetric HS* algorithms cannot be used with jwks_uri; "
                    "configure a shared secret via public_key instead."
                )
            if len(key_types) > 1:
                raise ValueError(
                    "Symmetric and asymmetric algorithms cannot be combined."
                )
            if public_key and _looks_like_pem_public_key(public_key):
                raise ValueError(
                    "Symmetric HS* algorithms require a shared secret, not a public key."
                )

        # Parse scopes if provided as string
        parsed_required_scopes = (
            parse_scopes(required_scopes) if required_scopes is not None else None
        )

        # Initialize parent TokenVerifier
        super().__init__(
            base_url=base_url,
            required_scopes=parsed_required_scopes,
        )

        self.algorithms = allowed_algorithms
        self.algorithm = allowed_algorithms[0] if len(allowed_algorithms) == 1 else None
        self.issuer = issuer
        self.audience = audience
        if not math.isfinite(jwks_refresh_interval) or jwks_refresh_interval < 0:
            raise ValueError("jwks_refresh_interval must be finite and non-negative")

        self.public_key = public_key
        self.jwks_uri = jwks_uri
        self.ssrf_safe = ssrf_safe
        self._http_client = http_client
        self.logger = get_logger(__name__)

        # Simple JWKS cache
        self._jwks_key_types = key_types
        self._jwks_cache: dict[str, dict[str, str]] = {}
        self._jwks_cache_time: float = 0
        self._cache_ttl = 3600  # 1 hour
        self._jwks_refresh_interval = jwks_refresh_interval
        self._jwks_last_refresh_attempt: float | None = None
        self._shared_jwks_refresh_lock = anyio.Lock()

    async def _get_verification_key(self, token: str) -> str | bytes:
        """Get the verification key for the token."""
        if self.public_key:
            return self.public_key

        # Extract kid (and alg, for a multi-algorithm verifier) from the token
        # header for JWKS lookup
        try:
            header = decode_jwt_header(token)
            kid = header.get("kid")
            if self.algorithm is not None:
                # Single algorithm: subclasses that override
                # _get_jwks_key(self, kid) keep working.
                return await self._get_jwks_key(kid)
            return await self._get_jwks_key_for_algorithm(kid, header.get("alg"))

        except (ValueError, KeyError, IndexError, json.JSONDecodeError) as e:
            raise ValueError(f"Failed to extract key ID from token: {e}") from e

    def _find_jwks_key(self, kid: str | None, key_type: str) -> str | None:
        keys = self._jwks_cache.get(key_type, {})
        if kid:
            return keys.get(kid)
        if len(keys) == 1:
            return next(iter(keys.values()))
        return None

    async def _get_jwks_key(self, kid: str | None) -> str:
        """Resolve a key for the configured algorithm.

        Only a single-algorithm verifier can look a key up by kid alone. A
        multi-algorithm verifier resolves keys by the token's alg through
        _get_jwks_key_for_algorithm.
        """
        if self.algorithm is None:
            raise ValueError(
                "A multi-algorithm verifier needs the token's alg for JWKS lookup"
            )
        return await self._get_jwks_key_for_algorithm(kid, self.algorithm)

    async def _get_jwks_key_for_algorithm(
        self, kid: str | None, algorithm: str | None
    ) -> str:
        """Resolve a key, sharing refreshes and retaining fresh cached keys."""
        if not self.jwks_uri:
            raise ValueError("JWKS URI not configured")

        if algorithm is None or algorithm not in self.algorithms:
            raise ValueError("An allowed algorithm is required for JWKS lookup")
        key_type = _key_type_for_algorithm(algorithm)

        current_time = time.monotonic()

        # Check cache first
        if current_time - self._jwks_cache_time < self._cache_ttl:
            key = self._find_jwks_key(kid, key_type)
            if key is not None:
                return key

        async with self._shared_jwks_refresh_lock:
            current_time = time.monotonic()
            if current_time - self._jwks_cache_time < self._cache_ttl:
                key = self._find_jwks_key(kid, key_type)
                if key is not None:
                    return key

            if (
                self._jwks_last_refresh_attempt is not None
                and current_time - self._jwks_last_refresh_attempt
                < self._jwks_refresh_interval
            ):
                raise ValueError(
                    "No matching fresh JWKS key; refresh available shortly"
                )

            self._jwks_last_refresh_attempt = current_time
            await self._refresh_jwks()

            key = self._find_jwks_key(kid, key_type)
            if key is not None:
                return key
            if kid:
                raise ValueError(f"Key ID '{kid}' not found in JWKS for {key_type}")
            if self._jwks_cache.get(key_type):
                raise ValueError("Multiple keys in JWKS but no key ID (kid) in token")
            raise ValueError(f"No {key_type} keys found in JWKS")

    async def _refresh_jwks(self) -> None:
        """Refresh the complete key set while holding the refresh lock."""
        # Fetch JWKS — with SSRF protection when enabled (untrusted URIs)
        try:
            jwks_data = await self._fetch_jwks()

            # Cache all usable keys. A key that cannot be converted is skipped
            # rather than failing the whole set — per RFC 7517 §5, clients
            # should ignore JWKs they don't understand. Otherwise one exotic
            # key published by the authorization server would reject every
            # token, including ones signed by supported keys in the same set
            # (#4515).
            keys: dict[str, dict[str, str]] = {}
            for key_data in jwks_data.get("keys", []):
                if not isinstance(key_data, dict):
                    self.logger.debug("Skipping non-object JWKS entry: %r", key_data)
                    continue
                key_kid = key_data.get("kid")
                key_type = key_data.get("kty")
                if (
                    not isinstance(key_type, str)
                    or key_type not in self._jwks_key_types
                ):
                    continue
                try:
                    public_key = _jwk_to_pem(key_data)
                except (JoseError, TypeError, KeyError, ValueError) as e:
                    self.logger.debug("Skipping unusable JWKS key %r: %s", key_kid, e)
                    continue

                keys.setdefault(key_type, {})[key_kid or "_default"] = public_key

            self._jwks_cache = keys
            self._jwks_cache_time = time.monotonic()

        except (SSRFError, SSRFFetchError) as e:
            self.logger.debug("JWKS fetch blocked by SSRF protection: %s", e)
            raise ValueError(f"Failed to fetch JWKS: {e}") from e
        except httpx2.HTTPError as e:
            raise ValueError(f"Failed to fetch JWKS: {e}") from e
        except json.JSONDecodeError as e:
            raise ValueError(f"Invalid JWKS JSON: {e}") from e
        except (JoseError, TypeError, KeyError, ValueError) as e:
            self.logger.debug("JWKS key processing failed: %s", e)
            raise ValueError(f"Failed to process JWKS: {e}") from e

    async def _fetch_jwks(self) -> dict[str, Any]:
        """Fetch JWKS data, using SSRF-safe or standard fetch based on config."""
        if not self.jwks_uri:
            raise ValueError("JWKS URI not configured")

        if self.ssrf_safe:
            content = await ssrf_safe_fetch(
                self.jwks_uri,
                max_size=65536,
                timeout=10.0,
                overall_timeout=30.0,
            )
            return json.loads(content)
        else:
            async with (
                contextlib.nullcontext(self._http_client)
                if self._http_client is not None
                else httpx2.AsyncClient(timeout=httpx2.Timeout(10.0))
            ) as client:
                response = await client.get(self.jwks_uri)
                response.raise_for_status()
                return response.json()

    def _validate_issuer(self, issuer: Any) -> bool:
        """Check a token's `iss` claim against the configured issuer(s).

        Subclasses override this to implement provider-specific rules, such as
        accepting a family of related issuers.
        """
        if isinstance(self.issuer, list):
            # self.issuer is a list - the token issuer must match one of them
            return issuer in self.issuer
        # self.issuer is a string - check for equality
        return issuer == self.issuer

    def _extract_scopes(self, claims: dict[str, Any]) -> list[str]:
        """
        Extract scopes from JWT claims. Supports both 'scope' and 'scp'
        claims.

        Checks the `scope` claim first (standard OAuth2 claim), then the `scp`
        claim (used by some Identity Providers).
        """
        for claim in ["scope", "scp"]:
            if claim in claims:
                if isinstance(claims[claim], str):
                    return claims[claim].split()
                elif isinstance(claims[claim], list):
                    return claims[claim]

        return []

    async def load_access_token(self, token: str) -> AccessToken | None:
        """
        Validate a JWT bearer token and return an AccessToken when the token is valid.

        Parameters:
            token (str): The JWT bearer token string to validate.

        Returns:
            AccessToken | None: An AccessToken populated from token claims if the token is valid; `None` if the token is expired or not yet valid, has an invalid signature or format, fails issuer/audience/scope validation, or any other validation error occurs.
        """
        try:
            header = decode_jwt_header(token)
            algorithm = header.get("alg")
            if not isinstance(algorithm, str) or algorithm not in self.algorithms:
                self.logger.debug("Token validation failed: JWT algorithm not allowed")
                return None
            if _has_unsupported_critical_headers(header):
                self.logger.debug(
                    "Token validation failed: unsupported critical JWT header"
                )
                return None

            verification_key = await self._get_verification_key(token)
            key = _import_key_for_algorithm(verification_key, algorithm)
            claims = jwt.decode(
                token,
                key,
                algorithms=[algorithm],
                registry=JWSRegistry(
                    algorithms=[algorithm],
                    strict_check_header=False,
                ),
            ).claims

            # Extract client ID early for logging
            client_id = (
                claims.get("client_id")
                or claims.get("azp")
                or claims.get("sub")
                or "unknown"
            )

            # Validate expiration. Kept at INFO (not WARNING like issuer/
            # audience/scope mismatches below) — expiry is expected-path noise
            # from normal token rotation, not a configuration error worth
            # surfacing by default.
            exp = claims.get("exp")
            if exp is not None and exp < time.time():
                self.logger.info(
                    "Bearer token rejected for client %s: token expired",
                    client_id,
                )
                return None

            # Reject tokens that are not yet valid (RFC 7519 §4.1.5).
            nbf = claims.get("nbf")
            if nbf is not None and nbf > time.time() + _NBF_CLOCK_SKEW_SECONDS:
                self.logger.info(
                    "Bearer token rejected for client %s: token not yet valid (nbf)",
                    client_id,
                )
                return None

            # Validate issuer - note we use issuer instead of issuer_url here because
            # issuer is optional, allowing users to make this check optional
            if self.issuer:
                iss = claims.get("iss")

                if not self._validate_issuer(iss):
                    self.logger.warning(
                        "Bearer token rejected for client %s: issuer mismatch "
                        "(got %r, expected %r)",
                        client_id,
                        iss,
                        self.issuer,
                    )
                    return None

            # Validate audience if configured
            if self.audience:
                aud = claims.get("aud")

                # Handle different combinations of audience types
                audience_valid = False
                if isinstance(self.audience, list):
                    # self.audience is a list - check if any expected audience is present
                    if isinstance(aud, list):
                        # Both are lists - check for intersection
                        audience_valid = any(
                            expected in aud for expected in self.audience
                        )
                    else:
                        # aud is a string - check if it's in our expected list
                        audience_valid = aud in cast(list, self.audience)
                else:
                    # self.audience is a string - use original logic
                    if isinstance(aud, list):
                        audience_valid = self.audience in aud
                    else:
                        audience_valid = aud == self.audience

                if not audience_valid:
                    self.logger.warning(
                        "Bearer token rejected for client %s: audience mismatch "
                        "(got %r, expected %r)",
                        client_id,
                        aud,
                        self.audience,
                    )
                    return None

            # Extract scopes
            scopes = self._extract_scopes(claims)

            # Check required scopes
            if self.required_scopes:
                token_scopes = set(scopes)
                required_scopes = set(self.required_scopes)
                if not required_scopes.issubset(token_scopes):
                    self.logger.warning(
                        "Bearer token rejected for client %s: missing required "
                        "scopes (has %s, requires %s)",
                        client_id,
                        sorted(token_scopes),
                        sorted(required_scopes),
                    )
                    missing_scopes = [
                        scope
                        for scope in self.required_scopes
                        if scope not in token_scopes
                    ]
                    record_underscoped_token_rejection(
                        claims,
                        missing_scopes=missing_scopes,
                        challenge_scopes=self.get_challenge_scopes(missing_scopes),
                    )
                    return None

            return AccessToken(
                token=token,
                client_id=str(client_id),
                scopes=scopes,
                expires_at=int(exp) if exp is not None else None,
                subject=claims.get("sub"),
                claims=claims,
            )

        except JoseError:
            self.logger.debug("Token validation failed: JWT signature/format invalid")
            return None
        except (ValueError, TypeError, KeyError, AttributeError) as e:
            self.logger.debug("Token validation failed: %s", str(e))
            return None

    async def verify_token(self, token: str) -> AccessToken | None:
        """
        Verify a bearer token and return access info if valid.

        This method implements the TokenVerifier protocol by delegating
        to our existing load_access_token method.

        Args:
            token: The JWT token string to validate

        Returns:
            AccessToken object if valid, None if invalid or expired
        """
        return await self.load_access_token(token)


class StaticTokenVerifier(TokenVerifier):
    """
    Simple static token verifier for testing and development.

    This verifier validates tokens against a predefined dictionary of valid token
    strings and their associated claims. When a token string matches a key in the
    dictionary, the verifier returns the corresponding claims as if the token was
    validated by a real authorization server.

    Use this when:
    - You're developing or testing locally without a real OAuth server
    - You need predictable tokens for automated testing
    - You want to simulate different users/scopes without complex setup
    - You're prototyping and need simple API key-style authentication

    WARNING: Never use this in production - tokens are stored in plain text!
    """

    def __init__(
        self,
        tokens: dict[str, dict[str, Any]],
        required_scopes: list[str] | None = None,
    ):
        """
        Initialize the static token verifier.

        Args:
            tokens: Dict mapping token strings to token metadata
                   Each token should have: client_id, scopes, expires_at (optional)
            required_scopes: Required scopes for all tokens
        """
        super().__init__(required_scopes=required_scopes)
        self.tokens = tokens

    async def verify_token(self, token: str) -> AccessToken | None:
        """Verify token against static token dictionary."""
        token_data = self.tokens.get(token)
        if not token_data:
            return None

        # Check expiration if present
        expires_at = token_data.get("expires_at")
        if expires_at is not None and expires_at < time.time():
            return None

        scopes = token_data.get("scopes", [])

        # Check required scopes
        if self.required_scopes:
            token_scopes = set(scopes)
            required_scopes = set(self.required_scopes)
            if not required_scopes.issubset(token_scopes):
                logger.debug(
                    f"Token missing required scopes. Has: {token_scopes}, Required: {required_scopes}"
                )
                return None

        return AccessToken(
            token=token,
            client_id=token_data["client_id"],
            scopes=scopes,
            expires_at=expires_at,
            subject=token_data.get("sub"),
            claims=token_data,
        )
