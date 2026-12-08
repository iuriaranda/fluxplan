package cli

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSchemaDialRefusesDocumentationAndTranslatedAddresses(t *testing.T) {
	for _, address := range []string{
		"192.0.2.1:443", "198.51.100.1:443", "203.0.113.1:443", // IPv4 documentation (RFC 5737)
		"192.88.99.1:443",        // deprecated 6to4 relay anycast (RFC 7526)
		"[::ffff:0:808:808]:443", // SIIT IPv4-translated (RFC 2765)
		"[::ffff:0:7f00:1]:443",  // SIIT IPv4-translated loopback
		"[::127.0.0.1]:443",      // deprecated IPv4-compatible
		"[::8.8.8.8]:443",        // deprecated IPv4-compatible
		"[::ffff:192.0.2.1]:443", // IPv4-mapped documentation
	} {
		require.ErrorIs(t, checkDialAddress("tcp", address, nil), errSchemaRefused, address)
	}
	for _, address := range []string{"8.8.8.8:443", "192.0.3.1:443", "198.51.101.1:443", "203.0.114.1:443", "[2606:4700::1111]:443"} {
		require.NoError(t, checkDialAddress("tcp", address, nil), address)
	}
}
