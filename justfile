# CairnKV 常用命令。门禁是 `just ci`；Linux 测试是 `just test-linux`（SC-17、SC-21）。

# staticcheck 钉版：用 go run 临时下载运行，不写进 go.mod（SC-17）。
staticcheck_version := "v0.8.2"

# Linux 测试使用的 Go 镜像，与 go.mod 的 go 指令保持一致（SC-12）。
linux_image := "golang:1.27"

# 本模块的全部 Go 文件。gofmt 对目录会递归，所以这里列文件，并排除 .autoresearch/ 等隐藏目录
go_files := "find . -name '*.go' -not -path './.*' -not -path '*/testdata/*'"

# 列出所有命令
default:
    @just --list

# 门禁：格式、vet、静态检查、单元测试（含依赖方向检查 test/arch）、竞态测试
ci: fmt-check vet staticcheck test race

# 就地格式化全部 Go 文件
fmt:
    gofmt -w $({{go_files}})

# 检查格式：有未格式化的文件就失败，并列出它们
fmt-check:
    #!/usr/bin/env sh
    unformatted=$(gofmt -l $({{go_files}}))
    if [ -n "$unformatted" ]; then
        echo "需要 gofmt 的文件："
        echo "$unformatted"
        exit 1
    fi

# go vet
vet:
    go vet ./...

# staticcheck（钉版见 staticcheck_version）
staticcheck:
    go run honnef.co/go/tools/cmd/staticcheck@{{staticcheck_version}} ./...

# 单元测试
test:
    go test ./...

# 竞态检测
race:
    go test -race ./...

# 在本机 Docker 的 Linux 容器里跑 vet、测试与竞态测试（SC-21）。
# 源码只读挂载；模块缓存、构建缓存、TMPDIR 各用一个命名卷，测试数据落在容器卷上，
# 不落在 macOS 目录的绑定挂载上（那里的 fsync 语义被稀释了）。
test-linux:
    docker run --rm \
        -v "{{justfile_directory()}}":/src:ro \
        -v cairnkv-gomod:/go/pkg/mod \
        -v cairnkv-gocache:/root/.cache/go-build \
        -v cairnkv-tmp:/work/tmp \
        -e TMPDIR=/work/tmp \
        -e GOFLAGS=-buildvcs=false \
        -w /src \
        {{linux_image}} \
        sh -c 'go vet ./... && go test ./... && go test -race ./...'
