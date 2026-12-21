package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
)

func TestQueueCommands(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_PASSWORD", "")
	src := filepath.Join(t.TempDir(), "Show")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "ep01.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	file := filepath.Join(config.DataDir(), "queue.json")
	tui, err := queue.New(file)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = tui.Add(queue.Job{Kind: queue.Download, Label: "↓ Show", Targets: []string{paths.FormatLocalTarget(src)}, DestDir: dest})
	_, _ = tui.Add(queue.Job{Kind: queue.Download, Label: "↓ Sumiu", Targets: []string{paths.FormatLocalTarget(filepath.Join(src, "nada"))}, DestDir: dest})
	_, _ = tui.Add(queue.Job{Kind: queue.Download, Label: "↓ Outro", Targets: []string{paths.FormatLocalTarget(filepath.Join(src, "outro"))}, DestDir: dest})

	run := func(wantErr bool, want string, args ...string) {
		t.Helper()
		var out strings.Builder
		root := NewRootCmd(nil)
		root.SetArgs(args)
		root.SetOut(&out)
		root.SetErr(&out)
		if err := root.Execute(); (err != nil) != wantErr || !strings.Contains(out.String(), want) {
			t.Errorf("anicli %q: %v, %q, want %q", args, err, out.String(), want)
		}
	}
	run(false, "Rodando em outro aniCLI aberto", "fila")
	run(false, "Nada a rodar", "fila", "run")
	run(true, "", "fila", "rm", "3")
	tui.Close()

	run(false, " 2. ↓ Sumiu\n    Ficou pela metade", "fila")
	run(true, "✓ ↓ Show", "fila", "run")
	if b, err := os.ReadFile(filepath.Join(dest, "Show", "ep01.mkv")); err != nil || string(b) != "video" {
		t.Errorf("downloaded %q, %v", b, err)
	}
	run(false, " 1. ↓ Sumiu\n    Falhou: ", "fila")
	run(false, "Tirada: ↓ Sumiu", "fila", "rm", "1")
	run(false, "Tirada: ↓ Outro", "fila", "rm", "all")
	run(false, "Nenhuma transferência na fila.", "fila")
}
