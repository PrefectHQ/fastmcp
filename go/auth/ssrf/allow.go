package ssrf

import "net/netip"

// The tables below copy the ones Python 3.15.0's ipaddress module uses for
// is_global and is_multicast, so IsAllowed answers as FastMCP's
// is_ip_allowed does, apart from the site-local range at the end of
// refusedPrefixes. testdata/ip_vectors.json holds that Python's answers for
// every boundary of every prefix here, and allow_test.go checks them.

// refusedPrefixes holds the addresses Python's is_global rejects, the
// multicast ranges that is_ip_allowed rejects on top of it, and the
// deprecated IPv6 site-local range, which Python allows.
var refusedPrefixes = prefixes(
	// IPv4 _private_networks.
	"0.0.0.0/8",
	"10.0.0.0/8",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.0.0.170/31",
	"192.0.2.0/24",
	"192.168.0.0/16",
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"240.0.0.0/4",
	"255.255.255.255/32",
	// Shared address space, which is_global rejects although it is not private.
	"100.64.0.0/10",
	// IPv6 _private_networks. Python answers for ::ffff:0:0/96 with the
	// embedded IPv4 address, so allowed4 unmaps those before using this table.
	"::1/128",
	"::/128",
	"64:ff9b:1::/48",
	"100::/64",
	"2001::/23",
	"2001:db8::/32",
	"2002::/16",
	"3fff::/20",
	"fc00::/7",
	"fe80::/10",
	// Multicast.
	"224.0.0.0/4",
	"ff00::/8",
	// IPv6 site-local, which RFC 3879 deprecated but some networks still
	// route internally. Python's is_global allows it.
	"fec0::/10",
)

// globalExceptions holds the addresses inside refusedPrefixes that Python's
// _private_networks_exceptions makes global again.
var globalExceptions = prefixes(
	"192.0.0.9/32",
	"192.0.0.10/32",
	"2001:1::1/128",
	"2001:1::2/128",
	"2001:3::/32",
	"2001:4:112::/48",
	"2001:20::/28",
	"2001:30::/28",
)

// An embedding names an IPv6 range whose addresses carry an IPv4 address,
// and the byte offsets of that IPv4 address. A router that translates the
// IPv6 address delivers the packet to the IPv4 one, so IsAllowed checks both.
type embedding struct {
	prefix netip.Prefix
	at     [4]int
	// xor is applied to each byte: Teredo stores the client address inverted.
	xor byte
}

var low32 = [4]int{12, 13, 14, 15}

// embeddings copies the forms Python's _embedded_ipv4_addresses decodes.
// Python skips the IPv4-compatible form for :: and ::1, but both are refused
// anyway, so taking the low 32 bits of every ::/96 address gives the same
// answer. Under Python 3.15's tables the 6to4, Teredo, and NAT64 local-use
// ranges are refused whole and IPv4-mapped addresses are answered by their
// IPv4 address, so those entries cannot change a result today; they stay so
// that this list keeps matching Python's code when its tables change.
var embeddings = []embedding{
	{prefix: netip.MustParsePrefix("::ffff:0:0/96"), at: low32},                  // IPv4-mapped
	{prefix: netip.MustParsePrefix("2002::/16"), at: [4]int{2, 3, 4, 5}},         // 6to4
	{prefix: netip.MustParsePrefix("2001::/32"), at: [4]int{4, 5, 6, 7}},         // Teredo server
	{prefix: netip.MustParsePrefix("2001::/32"), at: low32, xor: 0xff},           // Teredo client
	{prefix: netip.MustParsePrefix("::ffff:0:0:0/96"), at: low32},                // IPv4-translated
	{prefix: netip.MustParsePrefix("64:ff9b::/96"), at: low32},                   // NAT64
	{prefix: netip.MustParsePrefix("64:ff9b:1::/48"), at: [4]int{6, 7, 9, 10}},   // NAT64 local use, /48
	{prefix: netip.MustParsePrefix("64:ff9b:1::/48"), at: [4]int{7, 9, 10, 11}},  // /56
	{prefix: netip.MustParsePrefix("64:ff9b:1::/48"), at: [4]int{9, 10, 11, 12}}, // /64
	{prefix: netip.MustParsePrefix("64:ff9b:1::/48"), at: low32},                 // /96
	{prefix: netip.MustParsePrefix("::/96"), at: low32},                          // IPv4-compatible
}

// isatapIDs are the ISATAP interface identifiers (bytes 8 to 11) that put an
// IPv4 address in the low 32 bits of any prefix.
var isatapIDs = [][4]byte{{0x00, 0x00, 0x5e, 0xfe}, {0x02, 0x00, 0x5e, 0xfe}}

// IsAllowed reports whether a fetch may connect to ip: a public unicast
// address, and for an IPv6 address that carries an IPv4 address (IPv4-mapped,
// 6to4, Teredo, NAT64, IPv4-translated, IPv4-compatible, or ISATAP), one whose
// IPv4 address is also public unicast. It matches FastMCP's is_ip_allowed on
// Python 3.15, except that it also refuses the deprecated IPv6 site-local
// range, fec0::/10. An invalid address is not allowed, and a zone is ignored.
func IsAllowed(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	ip = ip.WithZone("")
	if ip.Is6() {
		for _, inner := range embeddedIPv4(ip) {
			if !allowed4(inner) {
				return false
			}
		}
	}
	return allowed4(ip)
}

// allowed4 is is_global and not is_multicast. Python answers both for an
// IPv4-mapped address with its IPv4 address, hence the Unmap.
func allowed4(ip netip.Addr) bool {
	ip = ip.Unmap()
	return !inAny(refusedPrefixes, ip) || inAny(globalExceptions, ip)
}

func embeddedIPv4(ip netip.Addr) []netip.Addr {
	b := ip.As16()
	var out []netip.Addr
	for _, e := range embeddings {
		if e.prefix.Contains(ip) {
			out = append(out, ipv4At(b, e.at, e.xor))
		}
	}
	for _, id := range isatapIDs {
		if [4]byte(b[8:12]) == id {
			out = append(out, ipv4At(b, low32, 0))
		}
	}
	return out
}

func ipv4At(b [16]byte, at [4]int, xor byte) netip.Addr {
	return netip.AddrFrom4([4]byte{b[at[0]] ^ xor, b[at[1]] ^ xor, b[at[2]] ^ xor, b[at[3]] ^ xor})
}

func inAny(set []netip.Prefix, ip netip.Addr) bool {
	for _, p := range set {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func prefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(s))
	for i, p := range s {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}
