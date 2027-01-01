package config

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTrustedProxies(t *testing.T) {
	t.Setenv("MANAGEMENT_TOKEN", "invented-management-token")
	for value, want := range map[string]string{
		"":                             "[]",
		"10.0.0.5, 192.168.0.0/16":     "[10.0.0.5/32 192.168.0.0/16]",
		"::1,2001:db8::/32":            "[::1/128 2001:db8::/32]",
		"10.0.0.5,ingress.example.com": `the invalid entry "ingress.example.com"`,
		"10.0.0.5,":                    `the invalid entry ""`,
		"10.0.0.0/33":                  `the invalid entry "10.0.0.0/33"`,
		"::ffff:10.0.0.5":              `the invalid entry "::ffff:10.0.0.5"`,
		"::ffff:10.0.0.0/104":          `the invalid entry "::ffff:10.0.0.0/104"`,
	} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("TRUSTED_PROXIES", value)
			cfg, err := New()
			if want[0] != '[' {
				require.EqualError(t, err, "TRUSTED_PROXIES has "+want+". Use addresses and CIDR ranges, for example 10.0.0.5,192.168.0.0/16")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, want, fmt.Sprint(cfg.TrustedProxies))
			assert.Equal(t, value == "", cfg.TrustedProxies == nil)
		})
	}
}
