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

# 在特权 Docker 容器的 loop 设备上分别格式化 ext4 与 xfs，跑真实 Linux 文件系统冒烟测试（SC-21、DU §12）。
# 说明：该检查验证系统调用序列在真实 ext4 / xfs 上全部成功，不模拟真实掉电。
test-linux-fs:
    docker run --rm --privileged \
        -v "{{justfile_directory()}}":/src:ro \
        -v cairnkv-gomod:/go/pkg/mod \
        -v cairnkv-gocache:/root/.cache/go-build \
        -e GOFLAGS=-buildvcs=false \
        -w /src \
        {{linux_image}} \
        sh -c 'set -eu; apt-get update -qq && apt-get install -y -qq e2fsprogs xfsprogs >/dev/null; \
            for fs in ext4 xfs; do \
                echo "=== testing on $fs ==="; \
                img="/tmp/${fs}.img"; mnt="/tmp/mnt_${fs}"; \
                truncate -s 256M "$img"; mkdir -p "$mnt"; \
                if [ "$fs" = "ext4" ]; then mkfs.ext4 -q -F "$img"; else mkfs.xfs -q -f "$img"; fi; \
                mount -o loop "$img" "$mnt"; \
                TMPDIR="$mnt" go test -v ./vfs ./test/crash -run "TestAcceptance1Kill9Process|TestVFS|TestPC1"; \
                umount "$mnt"; rm -f "$img"; \
            done'

# M1 退出验收压测：10 分钟 -race 模型对拍 + 20 秒 WAL 解析器模糊测试（D03 §4.4、§15.2）。
stress-m1:
    go test -race -v -timeout=15m ./test/model -run TestModelDifferential -model-duration=10m
    go test -fuzz=FuzzParseBytes -fuzztime=20s ./internal/wal
