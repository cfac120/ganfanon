#!/usr/bin/env bash
#
# fix-wsl-network.sh —— 修复 WSL2 下 Go 拉包"握手超时"的网络环境问题
#
# 背景:WSL2 里没有可用的默认 IPv6 路由,但 DNS 会优先返回 AAAA(IPv6)地址,
#      导致连接先撞死 IPv6、卡到超时再回退 IPv4。本脚本关闭 IPv6 干扰。
#      (Go 的 GOPROXY 镜像配置无需 root,已在会话中通过 `go env -w` 完成。)
#
# 用法:sudo bash scripts/fix-wsl-network.sh
#
set -euo pipefail

if [[ $EUID -ne 0 ]]; then
  echo "请用 root 运行:sudo bash $0" >&2
  exit 1
fi

CONF=/etc/sysctl.d/99-disable-ipv6.conf

echo "==> 运行时关闭 IPv6"
sysctl -w net.ipv6.conf.all.disable_ipv6=1
sysctl -w net.ipv6.conf.default.disable_ipv6=1

echo "==> 写入持久化配置:$CONF"
cat > "$CONF" <<'EOF'
# 关闭 IPv6:WSL2 无可用 IPv6 默认路由,AAAA 记录会导致连接超时后再回退 IPv4
net.ipv6.conf.all.disable_ipv6 = 1
net.ipv6.conf.default.disable_ipv6 = 1
EOF

echo "==> 校验当前 Go 网络配置(无需 root)"
go env GOPROXY GOSUMDB GOFLAGS || true

echo
echo "完成。建议重启 WSL 使持久化配置生效:在 Windows 侧执行  wsl --shutdown  后重开。"
