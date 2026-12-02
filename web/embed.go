// Package web 以 go:embed 暴露三端模板、自托管 vendor 脚本与手写 JS 模块，供 gateway 的
// internal/webrender 渲染（需求 GW10 / GW13、§八 ST12）。
//
// embed 必须落在本目录：go:embed 不支持 `..` 与包目录之外的路径，而 web/ 在仓库根、
// gateway 模块在 services/gateway/。本包是独立模块，与 pkg/ 同款经 go.work 的 use 引入、
// 并在 gateway 的 go.mod 里以 replace 兜底单模块构建；全项目只有 gateway import 它。
//
// 本包不含任何业务逻辑，不 import pkg/ 与任何 services/。
package web

import "embed"

// FS 的目录结构：
//   - client/、admin/、supplier/：三端 Go 模板（GW13）
//   - vendor/：自托管第三方脚本，对外路径 /static/vendor/*（FE6）
//   - static/：手写 JS 模块，对外路径 /static/app/*（FW3）
//
// all: 前缀让当前只含占位文件（.gitkeep）的目录也能嵌入——不带前缀时，目录内没有
// 任何可嵌入文件会导致编译失败。
//
//go:embed all:client all:admin all:supplier all:vendor all:static
var FS embed.FS
