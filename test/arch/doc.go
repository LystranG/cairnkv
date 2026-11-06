// Package arch 只含测试：用机械检查守住仓库的架构约束（SC-62）。
//
// 目前检查两件事：
//   - 依赖方向：docs/cairnkv-design-overview-go.md §6.2 的禁止规则，以及 internal 子包的层级；
//   - 第三方依赖：非标准库依赖只能来自白名单（CLAUDE.md §5「不引入非必要依赖」）。
//
// 新增 internal 子包时，必须先在 deps_test.go 的 internalLayers 里给它归层，否则测试失败。
package arch
