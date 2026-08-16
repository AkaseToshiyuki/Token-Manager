package upstreamhttp

import "net/netip"

var defaultAllowedPrefixes = mustPrefixes(
	"127.0.0.0/8",
	"::1/128",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"fc00::/7",
)

var permanentlyDeniedPrefixes = mustPrefixes(
	"0.0.0.0/8",
	"192.0.0.0/24",
	"240.0.0.0/4",
	"169.254.0.0/16",
	"224.0.0.0/4",
	"::/128",
	"fe80::/10",
	"ff00::/8",
	"fd00:ec2::254/128",
	"100.100.100.200/32",
)

type addressPolicy struct {
	allowed []netip.Prefix
}

func newAddressPolicy(additional []netip.Prefix) (addressPolicy, error) {
	allowed := make([]netip.Prefix, 0, len(defaultAllowedPrefixes)+len(additional))
	allowed = append(allowed, defaultAllowedPrefixes...)
	for _, prefix := range additional {
		if !prefix.IsValid() || prefix.Addr().Is4In6() {
			return addressPolicy{}, newError(CodeInvalidOptions)
		}
		allowed = append(allowed, prefix.Masked())
	}
	return addressPolicy{allowed: allowed}, nil
}

func (policy addressPolicy) permits(address netip.Addr) bool {
	if !address.IsValid() || address.Zone() != "" {
		return false
	}
	address = address.Unmap()
	if address.IsUnspecified() || address.IsLinkLocalUnicast() || address.IsLinkLocalMulticast() || address.IsMulticast() {
		return false
	}
	for _, prefix := range permanentlyDeniedPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	for _, prefix := range policy.allowed {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func mustPrefixes(values ...string) []netip.Prefix {
	prefixes := make([]netip.Prefix, len(values))
	for index, value := range values {
		prefixes[index] = netip.MustParsePrefix(value)
	}
	return prefixes
}
