package store

import (
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestRedisStoreCommandsRespectContextDeadlines(t *testing.T) {
	mr := miniredis.RunT(t)
	for _, mode := range []string{"standalone", ""} {
		t.Run(mode, func(t *testing.T) {
			s, err := NewRedisStore(t.Context(), config.RedisConfig{Addrs: []string{mr.Addr()}, Mode: mode})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if client, ok := s.Client().(*redis.Client); !ok || !client.Options().ContextTimeoutEnabled {
				t.Fatal("Redis socket deadlines must respect bounded operation contexts")
			}
		})
	}
}
