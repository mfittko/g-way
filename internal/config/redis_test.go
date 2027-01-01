package config

import (
	"crypto/tls"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestRedisOptions(t *testing.T) {
	for _, name := range []string{"REDIS_USERNAME", "REDIS_PASSWORD", "REDIS_TLS"} {
		t.Setenv(name, "")
	}
	opt, err := RedisOptions("redis.example.com:6380", 3)
	require.NoError(t, err)
	require.Equal(t, &redis.Options{Addr: "redis.example.com:6380", DB: 3}, opt)
	require.Equal(t, "redis://redis.example.com:6380/3", RedisURL(opt))

	const password = "p@s/s:w%o?r#d +"
	t.Setenv("REDIS_USERNAME", "app")
	t.Setenv("REDIS_PASSWORD", password)
	t.Setenv("REDIS_TLS", "true")
	opt, err = RedisOptions("redis.example.com:6380", 3)
	require.NoError(t, err)
	fromURL, err := redis.ParseURL(RedisURL(opt))
	require.NoError(t, err)
	for _, o := range []*redis.Options{opt, fromURL} {
		require.Equal(t, "redis.example.com:6380", o.Addr)
		require.Equal(t, 3, o.DB)
		require.Equal(t, "app", o.Username)
		require.Equal(t, password, o.Password)
		require.NotNil(t, o.TLSConfig)
		require.Equal(t, uint16(tls.VersionTLS12), o.TLSConfig.MinVersion)
		require.False(t, o.TLSConfig.InsecureSkipVerify)
	}
}
