package statistics

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"mihomo-tui/internal/domain"
)

// Closing a short-lived UI process must not hide later collector writes.
func TestCollectorWritesRemainVisibleAfterReaderProcessExits(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux POSIX file-lock regression")
	}
	s := openTestStore(t)
	sample(t, s, 0, "one", core(0, 0))
	sample(t, s, 1, "one", core(3, 4))
	read := func() domain.Object {
		t.Helper()
		result := filepath.Join(filepath.Dir(s.path), "reader-result.json")
		cmd := exec.Command(os.Args[0], "-test.run=^TestStatisticsReaderProcessHelper$", "-test.count=1")
		cmd.Env = append(os.Environ(), "MIHOMO_TEST_STATISTICS_PATH="+s.path, "MIHOMO_TEST_STATISTICS_RESULT="+result)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("reader process: %v\n%s", err, output)
		}
		raw, err := os.ReadFile(result)
		if err != nil {
			t.Fatal(err)
		}
		var out domain.Object
		if err = json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	assertNumber(t, read()["total"], 7)
	sample(t, s, 2, "one", core(8, 10))
	assertNumber(t, read()["total"], 18)
	// A second Store in the writer's process must also keep the writer's locks.
	second, err := New(s.path, "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	assertNumber(t, read()["total"], 18)
	sample(t, s, 3, "one", core(15, 15))
	assertNumber(t, read()["total"], 30)
}

func TestStatisticsReaderProcessHelper(t *testing.T) {
	path := os.Getenv("MIHOMO_TEST_STATISTICS_PATH")
	if path == "" {
		t.Skip("subprocess helper")
	}
	s, err := New(path, "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	out := query(t, s, "day", "app")
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(os.Getenv("MIHOMO_TEST_STATISTICS_RESULT"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}
