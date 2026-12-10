//! Which addresses a fetch may connect to.
//!
//! The tables copy the ones Python 3.15.0's `ipaddress` module uses for
//! `is_global` and `is_multicast`, so [`is_allowed`] answers exactly as
//! Python `FastMCP`'s `is_ip_allowed` does.  `tests/golden/ip_vectors.json`
//! holds that Python's answers for every boundary of every prefix here,
//! written by `interop/ip_vectors.py`.

use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};

/// An IPv4 or IPv6 prefix.
#[derive(Clone, Copy)]
enum Net {
    V4(u32, u32),
    V6(u128, u32),
}

impl Net {
    fn contains(self, ip: IpAddr) -> bool {
        match (self, ip) {
            (Self::V4(net, len), IpAddr::V4(ip)) => {
                u32::from(ip).checked_shr(32 - len).unwrap_or(0)
                    == net.checked_shr(32 - len).unwrap_or(0)
            }
            (Self::V6(net, len), IpAddr::V6(ip)) => {
                u128::from(ip).checked_shr(128 - len).unwrap_or(0)
                    == net.checked_shr(128 - len).unwrap_or(0)
            }
            _ => false,
        }
    }
}

// The tables are built at compile time, where coverage cannot see a
// function run, so their constructors are macros.
macro_rules! v4 {
    ($a:expr, $b:expr, $c:expr, $d:expr, $len:expr) => {
        Net::V4(u32::from_be_bytes([$a, $b, $c, $d]), $len)
    };
}

macro_rules! v6 {
    ([$($group:expr),* $(,)?], $len:expr) => {
        Net::V6(u128::from_be_bytes(Ipv6Addr::new($($group),*).octets()), $len)
    };
}

/// The addresses Python's `is_global` rejects, plus the multicast ranges
/// that `is_ip_allowed` rejects on top of it.
const REFUSED: [Net; 28] = [
    // IPv4 _private_networks.
    v4!(0, 0, 0, 0, 8),
    v4!(10, 0, 0, 0, 8),
    v4!(127, 0, 0, 0, 8),
    v4!(169, 254, 0, 0, 16),
    v4!(172, 16, 0, 0, 12),
    v4!(192, 0, 0, 0, 24),
    v4!(192, 0, 0, 170, 31),
    v4!(192, 0, 2, 0, 24),
    v4!(192, 168, 0, 0, 16),
    v4!(198, 18, 0, 0, 15),
    v4!(198, 51, 100, 0, 24),
    v4!(203, 0, 113, 0, 24),
    v4!(240, 0, 0, 0, 4),
    v4!(255, 255, 255, 255, 32),
    // Shared address space, which is_global rejects although it is not
    // private.
    v4!(100, 64, 0, 0, 10),
    // IPv6 _private_networks.  Python answers for ::ffff:0:0/96 with the
    // embedded IPv4 address, so `allowed_unicast` maps those to IPv4 first.
    v6!([0, 0, 0, 0, 0, 0, 0, 1], 128),
    v6!([0, 0, 0, 0, 0, 0, 0, 0], 128),
    v6!([0x64, 0xff9b, 1, 0, 0, 0, 0, 0], 48),
    v6!([0x100, 0, 0, 0, 0, 0, 0, 0], 64),
    v6!([0x2001, 0, 0, 0, 0, 0, 0, 0], 23),
    v6!([0x2001, 0xdb8, 0, 0, 0, 0, 0, 0], 32),
    v6!([0x2002, 0, 0, 0, 0, 0, 0, 0], 16),
    v6!([0x3fff, 0, 0, 0, 0, 0, 0, 0], 20),
    v6!([0xfc00, 0, 0, 0, 0, 0, 0, 0], 7),
    v6!([0xfe80, 0, 0, 0, 0, 0, 0, 0], 10),
    // Site-local, which RFC 3879 deprecated and Python allows.  Networks
    // that still route it are private, so it is refused here.
    v6!([0xfec0, 0, 0, 0, 0, 0, 0, 0], 10),
    // Multicast.
    v4!(224, 0, 0, 0, 4),
    v6!([0xff00, 0, 0, 0, 0, 0, 0, 0], 8),
];

/// The addresses inside [`REFUSED`] that Python's
/// `_private_networks_exceptions` makes global again.
const GLOBAL_EXCEPTIONS: [Net; 8] = [
    v4!(192, 0, 0, 9, 32),
    v4!(192, 0, 0, 10, 32),
    v6!([0x2001, 1, 0, 0, 0, 0, 0, 1], 128),
    v6!([0x2001, 1, 0, 0, 0, 0, 0, 2], 128),
    v6!([0x2001, 3, 0, 0, 0, 0, 0, 0], 32),
    v6!([0x2001, 4, 0x112, 0, 0, 0, 0, 0], 48),
    v6!([0x2001, 0x20, 0, 0, 0, 0, 0, 0], 28),
    v6!([0x2001, 0x30, 0, 0, 0, 0, 0, 0], 28),
];

/// An IPv6 range whose addresses carry an IPv4 address, with the byte
/// offsets of that address.  A router that translates the IPv6 address
/// delivers the packet to the IPv4 one, so [`is_allowed`] checks both.
struct Embedding {
    prefix: Net,
    at: [usize; 4],
    /// Applied to each byte: Teredo stores the client address inverted.
    xor: u8,
}

const LOW32: [usize; 4] = [12, 13, 14, 15];

macro_rules! embedding {
    ($prefix:expr, $at:expr) => {
        Embedding {
            prefix: $prefix,
            at: $at,
            xor: 0,
        }
    };
}

/// The forms Python's `_embedded_ipv4_addresses` decodes.  Python skips the
/// IPv4-compatible form for `::` and `::1`, but both are refused anyway, so
/// taking the low 32 bits of every `::/96` address gives the same answer.
/// Under Python 3.15's tables the 6to4, Teredo, and NAT64 local-use ranges
/// are refused whole and IPv4-mapped addresses are answered by their IPv4
/// address, so those entries cannot change a result today; they stay so
/// that this list keeps matching Python's code when its tables change.
const EMBEDDINGS: [Embedding; 11] = [
    // IPv4-mapped.
    embedding!(v6!([0, 0, 0, 0, 0, 0xffff, 0, 0], 96), LOW32),
    // 6to4.
    embedding!(v6!([0x2002, 0, 0, 0, 0, 0, 0, 0], 16), [2, 3, 4, 5]),
    // Teredo server, then client.
    embedding!(v6!([0x2001, 0, 0, 0, 0, 0, 0, 0], 32), [4, 5, 6, 7]),
    Embedding {
        prefix: v6!([0x2001, 0, 0, 0, 0, 0, 0, 0], 32),
        at: LOW32,
        xor: 0xff,
    },
    // IPv4-translated.
    embedding!(v6!([0, 0, 0, 0, 0xffff, 0, 0, 0], 96), LOW32),
    // NAT64.
    embedding!(v6!([0x64, 0xff9b, 0, 0, 0, 0, 0, 0], 96), LOW32),
    // NAT64 local use, at each of its four prefix lengths.
    embedding!(v6!([0x64, 0xff9b, 1, 0, 0, 0, 0, 0], 48), [6, 7, 9, 10]),
    embedding!(v6!([0x64, 0xff9b, 1, 0, 0, 0, 0, 0], 48), [7, 9, 10, 11]),
    embedding!(v6!([0x64, 0xff9b, 1, 0, 0, 0, 0, 0], 48), [9, 10, 11, 12]),
    embedding!(v6!([0x64, 0xff9b, 1, 0, 0, 0, 0, 0], 48), LOW32),
    // IPv4-compatible.
    embedding!(v6!([0, 0, 0, 0, 0, 0, 0, 0], 96), LOW32),
];

/// The ISATAP interface identifiers (bytes 8 to 11) that put an IPv4
/// address in the low 32 bits of any prefix.
const ISATAP_IDS: [[u8; 4]; 2] = [[0x00, 0x00, 0x5e, 0xfe], [0x02, 0x00, 0x5e, 0xfe]];

/// Whether a fetch may connect to `ip`: a public unicast address, and for
/// an IPv6 address that carries an IPv4 address (IPv4-mapped, 6to4,
/// Teredo, NAT64, IPv4-translated, IPv4-compatible, or ISATAP), one whose
/// IPv4 address is also public unicast.  It answers as Python `FastMCP`'s
/// `is_ip_allowed` does on Python 3.15.
pub fn is_allowed(ip: IpAddr) -> bool {
    if let IpAddr::V6(v6) = ip
        && embedded_ipv4(v6)
            .into_iter()
            .any(|inner| !allowed_unicast(IpAddr::V4(inner)))
    {
        return false;
    }
    allowed_unicast(ip)
}

/// Python's `is_global and not is_multicast`.  Python answers both for an
/// IPv4-mapped address with its IPv4 address, hence `to_canonical`.
fn allowed_unicast(ip: IpAddr) -> bool {
    let ip = ip.to_canonical();
    let within = |nets: &[Net]| nets.iter().any(|net| net.contains(ip));
    !within(&REFUSED) || within(&GLOBAL_EXCEPTIONS)
}

fn embedded_ipv4(ip: Ipv6Addr) -> Vec<Ipv4Addr> {
    let bytes = ip.octets();
    let at = |offsets: [usize; 4], xor: u8| Ipv4Addr::from(offsets.map(|i| bytes[i] ^ xor));
    let forms = EMBEDDINGS
        .iter()
        .filter(|form| form.prefix.contains(IpAddr::V6(ip)))
        .map(|form| at(form.at, form.xor));
    let isatap = ISATAP_IDS
        .iter()
        .filter(|id| bytes[8..12] == id[..])
        .map(|_| at(LOW32, 0));
    forms.chain(isatap).collect()
}

#[cfg(test)]
mod tests {
    use std::net::IpAddr;

    use serde::Deserialize;

    use super::is_allowed;

    #[derive(Deserialize)]
    struct Vectors {
        vectors: Vec<Vector>,
    }

    #[derive(Debug, PartialEq, Deserialize)]
    struct Vector {
        ip: String,
        allowed: bool,
    }

    /// The address a vector names.  A Rust address has no zone, as in
    /// `fe80::1%eth0`, and Python's answer does not depend on one.
    fn address(vector: &Vector) -> IpAddr {
        let (ip, _zone) = vector.ip.split_once('%').unwrap_or((&vector.ip, ""));
        ip.parse().unwrap()
    }

    fn vectors() -> Vectors {
        let path = concat!(env!("CARGO_MANIFEST_DIR"), "/tests/golden/ip_vectors.json");
        let text = std::fs::read_to_string(path).unwrap();
        serde_json::from_str(&text).unwrap()
    }

    /// Whether this port refuses an address on purpose that Python allows:
    /// the deprecated site-local range `fec0::/10`.
    fn refused_on_purpose(ip: IpAddr) -> bool {
        matches!(ip, IpAddr::V6(v6) if v6.segments()[0] & 0xffc0 == 0xfec0)
    }

    #[test]
    fn every_address_is_judged_as_python_judges_it() {
        let wrong: Vec<Vector> = vectors()
            .vectors
            .into_iter()
            .filter(|vector| !refused_on_purpose(address(vector)))
            .filter(|vector| is_allowed(address(vector)) != vector.allowed)
            .collect();
        assert_eq!(wrong, Vec::new());
    }

    #[rstest::rstest]
    #[case::start("fec0::")]
    #[case::inside("fec0::1")]
    #[case::end("feff:ffff:ffff:ffff:ffff:ffff:ffff:ffff")]
    #[case::mapped_into_nat64("64:ff9b::a00:1")]
    fn site_local_and_private_addresses_are_refused(#[case] ip: &str) {
        assert!(!is_allowed(ip.parse().unwrap()));
    }
}
