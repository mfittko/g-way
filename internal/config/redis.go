package config

import (
	"crypto/tls"
	"fmt"
	"net/url"
	"os"
	"strconv"

	"github.com/redis/go-redis/v9"
)

// RedisOptions returns the connection options for the event bus. REDIS_USERNAME, REDIS_PASSWORD and REDIS_TLS complete the address.
func RedisOptions(addr string, db int) (*redis.Options, error) {
	opt := &redis.Options{Addr: addr, DB: db, Username: os.Getenv("REDIS_USERNAME"), Password: os.Getenv("REDIS_PASSWORD")}
	if v := os.Getenv("REDIS_TLS"); v != "" {
		on, err := strconv.ParseBool(v)
		if err != nil { // no fallback: without TLS, the client would send the password unencrypted
			return nil, fmt.Errorf("REDIS_TLS must be true or false")
		}
		if on {
			opt.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
	}
	return opt, nil
}

// RedisURL returns the options as a URL for the cache. The URL holds the password, so do not log it.
func RedisURL(opt *redis.Options) string {
	u := url.URL{Scheme: "redis", Host: opt.Addr, Path: "/" + strconv.Itoa(opt.DB)}
	if opt.TLSConfig != nil {
		u.Scheme = "rediss"
	}
	if opt.Password != "" {
		u.User = url.UserPassword(opt.Username, opt.Password)
	}
	return u.String()
}
