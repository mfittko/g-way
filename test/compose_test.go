package test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// The proxy and the admin service are for other computers. Redis and the databases are not.
func TestComposeFile(t *testing.T) {
	var file struct {
		Services map[string]struct {
			Ports       []string
			Environment yaml.Node
		}
	}
	require.NoError(t, yaml.Unmarshal([]byte(readFile(t, "../docker-compose.yml")), &file))

	for _, name := range []string{"postgres", "postgres-test", "mysql", "mysql-test", "redis"} {
		assert.NotEmpty(t, file.Services[name].Ports, "%s must publish a port on this computer", name)
	}
	for name, service := range file.Services {
		if slices.Contains([]string{"llm-proxy", "llm-proxy-mysql", "admin"}, name) {
			continue
		}
		for _, port := range service.Ports {
			assert.Regexp(t, `^127\.0\.0\.1:`, port, "%s publishes a port on all interfaces", name)
		}
	}

	for _, name := range []string{"llm-proxy", "llm-proxy-mysql"} {
		var env map[string]*string
		node := file.Services[name].Environment
		require.NoError(t, node.Decode(&env))
		for _, key := range []string{"ENCRYPTION_KEY", "REQUIRE_ENCRYPTION_KEY", "OBSERVABILITY_ENABLED"} {
			value, ok := env[key]
			assert.True(t, ok && value == nil, "%s must pass %s without a value", name, key)
		}
	}
	var admin []string
	node := file.Services["admin"].Environment
	require.NoError(t, node.Decode(&admin))
	assert.Contains(t, admin, "MANAGEMENT_TOKEN", "admin must pass MANAGEMENT_TOKEN without a value")
}
