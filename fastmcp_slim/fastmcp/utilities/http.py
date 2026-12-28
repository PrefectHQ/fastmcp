import socket
from urllib.parse import urlparse


def is_http_url(url: str) -> bool:
    """Return whether `url` uses the `http` or `https` scheme.

    URL schemes are case-insensitive (RFC 3986 section 3.1), so `HTTPS://host`
    counts, while lookalike prefixes such as `httpx://` or `http_server` do not.
    """
    return urlparse(url).scheme.lower() in {"http", "https"}


def find_available_port(host: str = "127.0.0.1") -> int:
    """Find an available port by letting the OS assign one."""
    family = socket.AF_INET6 if ":" in host else socket.AF_INET
    with socket.socket(family, socket.SOCK_STREAM) as s:
        s.bind((host, 0))
        return s.getsockname()[1]
