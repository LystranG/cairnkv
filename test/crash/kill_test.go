package crash

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/LystranG/cairnkv"
)

const killHelperEnv = "CAIRNKV_KILL_HELPER_DIR"
const killHelperModeEnv = "CAIRNKV_KILL_HELPER_MODE"

// TestAcceptance1Kill9Process 验证草案验收标准 1：
// 分别在 SyncAlways 与 SyncGroupCommit 档位下写入数据并确认后，对真实子进程发送 SIGKILL，
// 重启重新打开真实数据目录，断言全部已确认写入完整可读。
func TestAcceptance1Kill9Process(t *testing.T) {
	// 子进程入口。
	if dir := os.Getenv(killHelperEnv); dir != "" {
		runKillHelper(dir, os.Getenv(killHelperModeEnv))
		return
	}

	for _, modeName := range []string{"SyncGroupCommit", "SyncAlways"} {
		t.Run(modeName, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^TestAcceptance1Kill9Process$")
			cmd.Env = append(os.Environ(),
				killHelperEnv+"="+dir,
				killHelperModeEnv+"="+modeName,
			)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatalf("StdoutPipe: %v", err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatalf("start child: %v", err)
			}

			scanner := bufio.NewScanner(stdout)
			if !scanner.Scan() || strings.TrimSpace(scanner.Text()) != "READY" {
				_ = cmd.Process.Kill()
				t.Fatalf("child did not print READY (line=%q err=%v)", scanner.Text(), scanner.Err())
			}

			// 立即发送 SIGKILL，不给子进程任何 Close 或清理机会。
			if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
				t.Fatalf("SIGKILL child: %v", err)
			}
			_ = cmd.Wait()

			// 重启打开同一真实目录，断言全部 50 条已确认写入可读。
			db, err := cairnkv.Open(dir, &cairnkv.Options{MemTableSize: 64 << 10})
			if err != nil {
				t.Fatalf("reopen after SIGKILL: %v", err)
			}
			defer db.Close()

			for i := range 50 {
				k := fmt.Appendf(nil, "key-%03d", i)
				want := fmt.Sprintf("val-%03d", i)
				got, err := db.Get(k)
				if err != nil || string(got) != want {
					t.Fatalf("after SIGKILL Get(%s) = (%q, %v), want (%q, nil)", k, got, err, want)
				}
			}
		})
	}
}

func runKillHelper(dir, modeName string) {
	mode := cairnkv.SyncGroupCommit
	if modeName == "SyncAlways" {
		mode = cairnkv.SyncAlways
	}
	db, err := cairnkv.Open(dir, &cairnkv.Options{
		SyncMode:     mode,
		MemTableSize: 64 << 10,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper Open: %v\n", err)
		os.Exit(2)
	}
	for i := range 50 {
		k := fmt.Appendf(nil, "key-%03d", i)
		v := fmt.Appendf(nil, "val-%03d", i)
		if err := db.Set(k, v, nil); err != nil {
			fmt.Fprintf(os.Stderr, "helper Set %d: %v\n", i, err)
			os.Exit(3)
		}
	}
	// 故意不调用 Close，通知父进程立即发送 SIGKILL。
	fmt.Println("READY")
	select {}
}
