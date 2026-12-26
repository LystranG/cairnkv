// Command cairnkv-cli 提供 CairnKV 的命令行工具。
// M1 实现 dump 子命令，按字段加注释打印 WAL 文件头、物理 chunk 与逻辑记录，
// 并指出残尾位置与损坏原因（I-5(c)）。
package main

import (
	"fmt"
	"os"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "cairnkv-cli: %v\n", err)
		os.Exit(1)
	}
}
