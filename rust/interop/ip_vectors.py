#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.10"
# ///
"""Print the address vectors that fastmcp-sdk-auth checks ssrf::is_allowed against.

Regenerate ip_vectors.json from the repository root with:

    uv run --python 3.15 --script interop/ip_vectors.py \
        > crates/fastmcp-sdk-auth/tests/golden/ip_vectors.json

is_ip_allowed and _embedded_ipv4_addresses are copied from FastMCP's
fastmcp/server/auth/ssrf.py. Python's ipaddress tables change between
releases, so the JSON records the Python version that produced it; the
tables in crates/fastmcp-sdk-auth/src/ssrf/allow.rs match that version.
"""

from __future__ import annotations

import ipaddress
import json
import random
import sys

NAT64_PREFIXES: tuple[
    tuple[ipaddress.IPv6Network, tuple[tuple[int, int, int, int], ...]], ...
] = (
    (ipaddress.IPv6Network("64:ff9b::/96"), ((12, 13, 14, 15),)),
    (
        ipaddress.IPv6Network("64:ff9b:1::/48"),
        (
            (6, 7, 9, 10),
            (7, 9, 10, 11),
            (9, 10, 11, 12),
            (12, 13, 14, 15),
        ),
    ),
)
LOW32_OFFSETS = (12, 13, 14, 15)
IPV4_TRANSLATED_PREFIX = ipaddress.IPv6Network("0:0:0:0:ffff:0:0:0/96")
ISATAP_INTERFACE_IDS = (b"\x00\x00\x5e\xfe", b"\x02\x00\x5e\xfe")


def _embedded_ipv4_addresses(
    ip: ipaddress.IPv6Address,
) -> set[ipaddress.IPv4Address]:
    candidates: set[ipaddress.IPv4Address] = set()
    packed = ip.packed

    def from_offsets(offsets: tuple[int, int, int, int]) -> ipaddress.IPv4Address:
        return ipaddress.IPv4Address(bytes(packed[i] for i in offsets))

    if ip.ipv4_mapped:
        candidates.add(ip.ipv4_mapped)
    if ip.sixtofour:
        candidates.add(ip.sixtofour)
    if ip.teredo:
        server, client = ip.teredo
        candidates.update((server, client))
    if ip in IPV4_TRANSLATED_PREFIX:
        candidates.add(from_offsets(LOW32_OFFSETS))

    for prefix, offset_options in NAT64_PREFIXES:
        if ip in prefix:
            candidates.update(from_offsets(offsets) for offsets in offset_options)

    if int(ip) >> 32 == 0 and not ip.is_loopback and not ip.is_unspecified:
        candidates.add(from_offsets(LOW32_OFFSETS))

    if packed[8:12] in ISATAP_INTERFACE_IDS:
        candidates.add(from_offsets(LOW32_OFFSETS))

    return candidates


def is_ip_allowed(ip_str: str) -> bool:
    try:
        ip = ipaddress.ip_address(ip_str)
    except ValueError:
        return False

    if isinstance(ip, ipaddress.IPv6Address):
        if any(
            not is_ip_allowed(str(embedded_ip))
            for embedded_ip in _embedded_ipv4_addresses(ip)
        ):
            return False

    if not ip.is_global:
        return False

    return not ip.is_multicast


def boundaries(network: str) -> list[str]:
    """Return the first and last address of network and the one on each side."""
    net = ipaddress.ip_network(network)
    cls = type(net.network_address)
    top = 2**net.max_prefixlen - 1
    out = []
    for value in (
        int(net.network_address) - 1,
        int(net.network_address),
        int(net.broadcast_address),
        int(net.broadcast_address) + 1,
    ):
        if 0 <= value <= top:
            out.append(str(cls(value)))
    return out


# Every prefix Python's is_global, is_multicast, or _embedded_ipv4_addresses
# consults, read from the running interpreter so a new table entry is covered.
v4 = ipaddress._IPv4Constants
v6 = ipaddress._IPv6Constants
PREFIXES = [
    *(str(n) for n in v4._private_networks),
    *(str(n) for n in v4._private_networks_exceptions),
    str(v4._public_network),
    str(v4._multicast_network),
    *(str(n) for n in v6._private_networks),
    *(str(n) for n in v6._private_networks_exceptions),
    str(v6._multicast_network),
    "2002::/16",  # 6to4
    "2001::/32",  # Teredo
    "::ffff:0:0/96",  # IPv4-mapped
    "::ffff:0:0:0/96",  # IPv4-translated
    "64:ff9b::/96",  # NAT64
    "64:ff9b:1::/48",  # NAT64 local use
    "::/96",  # IPv4-compatible
]

# IPv4 addresses to embed: refused ones from several tables, an exception
# inside a refused prefix, and public ones.
EMBEDDED = [
    "127.0.0.1",
    "10.1.2.3",
    "169.254.169.254",
    "100.64.0.1",
    "192.0.0.9",
    "192.168.1.1",
    "224.0.0.1",
    "0.0.0.0",
    "255.255.255.255",
    "8.8.8.8",
    "1.1.1.1",
    "93.184.216.34",
]


def v4_bytes(addr: str) -> bytes:
    return ipaddress.IPv4Address(addr).packed


def v6_from(prefix: bytes, tail: bytes = b"") -> str:
    raw = prefix + b"\x00" * (16 - len(prefix) - len(tail)) + tail
    return str(ipaddress.IPv6Address(raw))


def nat64_local(addr: str, offsets: tuple[int, int, int, int]) -> str:
    """Put addr at offsets in 64:ff9b:1::/48 and 8s everywhere else, so only
    those offsets decode to addr and the others decode to public addresses."""
    raw = bytearray(b"\x00\x64\xff\x9b\x00\x01" + b"\x08" * 10)
    raw[8] = 0  # the u-octet, which no offset reads
    for i, byte in zip(offsets, v4_bytes(addr)):
        raw[i] = byte
    return str(ipaddress.IPv6Address(bytes(raw)))


def embedded_forms(addr: str) -> list[str]:
    b = v4_bytes(addr)
    public_client = bytes(x ^ 0xFF for x in v4_bytes("8.8.8.8"))
    client = bytes(x ^ 0xFF for x in b)
    forms = [
        f"::ffff:{addr}",  # IPv4-mapped
        v6_from(b"\x20\x02" + b),  # 6to4
        v6_from(b"\x20\x01\x00\x00" + b, public_client),  # Teredo server
        v6_from(b"\x20\x01\x00\x00" + v4_bytes("8.8.8.8"), client),  # Teredo client
        v6_from(b"", b"\xff\xff\x00\x00" + b),  # IPv4-translated
        v6_from(b"\x00\x64\xff\x9b", b),  # NAT64
        *(nat64_local(addr, offsets) for offsets in NAT64_PREFIXES[1][1]),
        v6_from(b"", b),  # IPv4-compatible
        v6_from(b"\x26\x06\x47\x00", b"\x00\x00\x5e\xfe" + b),  # ISATAP
        v6_from(b"\x26\x06\x47\x00", b"\x02\x00\x5e\xfe" + b),  # ISATAP, global
        v6_from(b"\xfe\x80", b"\x00\x00\x5e\xfe" + b),  # ISATAP, link-local
    ]
    return forms


def main() -> None:
    addresses: list[str] = []
    for prefix in PREFIXES:
        addresses.extend(boundaries(prefix))
    for addr in EMBEDDED:
        addresses.append(addr)
        addresses.extend(embedded_forms(addr))

    addresses.extend(
        [
            "0.0.0.0",
            "255.255.255.255",
            "::",
            "::1",
            "::2",
            "::ffff:0",
            "::1:0:0",
            "fe80::1%eth0",
            "2606:4700::1%eth0",
            "8.8.8.8",
            "2001:4860:4860::8888",
            "2606:4700:4700::1111",
        ]
    )

    rng = random.Random(20260710)
    for _ in range(60):
        addresses.append(str(ipaddress.IPv4Address(rng.getrandbits(32))))
    for _ in range(40):
        # Global unicast space is 2000::/3.
        value = (0b001 << 125) | rng.getrandbits(125)
        addresses.append(str(ipaddress.IPv6Address(value)))

    seen: set[str] = set()
    vectors = []
    for addr in addresses:
        if addr in seen:
            continue
        seen.add(addr)
        vectors.append({"ip": addr, "allowed": is_ip_allowed(addr)})

    print("{")
    print(f'  "python": {json.dumps(sys.version.split()[0])},')
    print('  "vectors": [')
    print(",\n".join("    " + json.dumps(v) for v in vectors))
    print("  ]")
    print("}")


if __name__ == "__main__":
    main()
