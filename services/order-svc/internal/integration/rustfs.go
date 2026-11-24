//go:build integration

// RustFS 对象存储共享容器（S3 API）。

package integration

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// —— RustFS（GC47 双端点真实对象存储；镜像 tag 与 docker-compose.infra.yml 一致）——

var (
	rustfsOnce   sync.Once
	rustfsErr    error
	rustfsAddr   string
	rustfsKey    = "test-access"
	rustfsSecret = "test-secret"
)

// RustFS 启动共享 rustfs/rustfs:latest 容器（S3 API :9000）。
func RustFS(t *testing.T) string {
	t.Helper()
	rustfsOnce.Do(func() {
		ctx := context.Background()
		req := testcontainers.ContainerRequest{
			Image:        "rustfs/rustfs:latest",
			Cmd:          []string{"--address", ":9000", "/data"},
			ExposedPorts: []string{"9000/tcp"},
			Env: map[string]string{
				"RUSTFS_ACCESS_KEY": rustfsKey, "RUSTFS_SECRET_KEY": rustfsSecret,
				"RUSTFS_ROOT_USER": rustfsKey, "RUSTFS_ROOT_PASSWORD": rustfsSecret,
			},
			WaitingFor: wait.ForListeningPort("9000/tcp").WithStartupTimeout(60 * time.Second),
		}
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: req, Started: true,
		})
		if err != nil {
			rustfsErr = err
			return
		}
		h, err := c.Host(ctx)
		if err != nil {
			rustfsErr = err
			return
		}
		p, err := c.MappedPort(ctx, "9000/tcp")
		if err != nil {
			rustfsErr = err
			return
		}
		rustfsAddr = fmt.Sprintf("%s:%s", h, p.Port())
	})
	require.NoError(t, rustfsErr, "start RustFS container")
	return rustfsAddr
}
