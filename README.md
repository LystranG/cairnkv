# CairnKV

用 Go 实现的嵌入式 LSM-Tree 键值引擎，目的是通过开发来学习存储引擎原理。

- 模块路径：`github.com/LystranG/cairnkv`
- 许可证：Apache-2.0
- 当前进度：见 [`docs/progress.md`](docs/progress.md)

## 规格

| 文档 | 内容 |
|---|---|
| [`docs/file-format.md`](docs/file-format.md) | 磁盘字节布局、解析判定、错误分类 |
| [`docs/durability.md`](docs/durability.md) | 确认语义、协议步骤、崩溃恢复 |
| [`docs/spec-closure.md`](docs/spec-closure.md) | 各项设计决定及其理由 |
| [`docs/cairnkv-design-overview-go.md`](docs/cairnkv-design-overview-go.md) | 需求与工程规范 |

## 常用命令

需要 Go 1.27 与 [just](https://github.com/casey/just)。

```sh
just            # 列出所有命令
just ci         # 门禁：gofmt、go vet、staticcheck、单元测试、竞态测试、依赖方向检查
just test-linux # 在本机 Docker 的 Linux 容器中跑测试
```
