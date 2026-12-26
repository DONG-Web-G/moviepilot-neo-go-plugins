package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk/conformance"
)

// TestMeowMsgConformance 使用 Plugin API v1 官方一致性套件拉起真实插件进程做端到端校验。
// 该套件要求可执行文件严格等于 manifest.binary（无平台后缀），Windows 下无法直接 exec 无扩展名 PE，故跳过。
func TestMeowMsgConformance(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("一致性套件需在 Linux/macOS 运行（manifest.binary 为无后缀可执行文件）")
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	m, err := pluginsdk.LoadManifestFile(filepath.Join(cwd, "manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(cwd, filepath.FromSlash(m.Binary))
	cmd := exec.Command("go", "build", "-o", binPath, ".")
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, bErr := cmd.CombinedOutput(); bErr != nil {
		t.Fatalf("编译插件失败: %v\n%s", bErr, string(out))
	}
	defer os.Remove(binPath)

	conformance.Assert(t, cwd, conformance.Options{CoreVersion: "v2.0.0-go"})
}
