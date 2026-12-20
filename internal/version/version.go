// Package version 保存 TokenManager 的发布版本号。
//
// Version 是整个程序唯一的版本数据源：命令行 --version 输出与管理面
// GET /api/admin/v1/server-info 均引用此常量。发布新版本时只需修改这
// 一处，不要再在 main.go、web/package.json 或前端组件里散落版本字符串。
package version

// Version 是当前 TokenManager 发布版本（语义化版本号，不含 v 前缀）。
const Version = "0.2.19"
