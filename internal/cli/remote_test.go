package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
)

func TestRemoteMove(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone indisponível")
	}
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	root, conf := t.TempDir(), ""
	for _, name := range []string{"conta", "conta2", "outra"} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Join(dir, "Animes"), 0o755); err != nil {
			t.Fatal(err)
		}
		conf += fmt.Sprintf("[%s]\ntype = alias\nremote = %s\n", name, dir)
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(root, "rclone.conf"))
	if err := os.WriteFile(filepath.Join(root, "rclone.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	put := func(p string) {
		t.Helper()
		p = filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("conteúdo"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	has := func(files ...string) {
		t.Helper()
		for _, p := range files {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); err != nil {
				t.Error(err)
			}
		}
	}
	run := func(wantErr, want string, args ...string) {
		t.Helper()
		var out strings.Builder
		cmd := NewRootCmd(nil)
		cmd.SetArgs(append([]string{"remote", "move"}, args...))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.ExecuteContext(t.Context())
		if (err != nil) != (wantErr != "") || err != nil && !strings.Contains(err.Error(), wantErr) || !strings.Contains(out.String(), want) {
			t.Errorf("move %q: %v, %q, want %q and %q", args, err, out.String(), wantErr, want)
		}
	}
	save := func(remotes ...string) {
		t.Helper()
		if err := config.Save(config.Settings{DefaultRemote: remotes[0], ExtraRemotes: remotes[1:]}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"conta/Animes/Letra S/Show.tar.enc", "conta/Animes/Letra S/Show.part2.tar.enc", "conta/Animes/Letra T/Um.tar.enc", "conta/Animes/Letra T/Dois.tar.enc"} {
		put(p)
	}

	save("conta:Animes")
	run("adicione outro", "", "Show.tar.enc", "--to", "conta2")
	save("conta:Animes", "conta2:Animes", "outra:Animes")
	run("não é um dos remotos", "", "Show.tar.enc", "--to", "gdrive")
	run("não é um dos remotos", "", "Show.tar.enc", "--to", "")
	run("não é um dos remotos", "", "Show.tar.enc", "--to", "co") // more than one starts so
	run("to", "", "Show.tar.enc")
	has("conta/Animes/Letra S/Show.tar.enc")

	run("", "✓ Show.tar.enc: 2 arquivo(s) movido(s) para outra:Animes", "Show.tar.enc", "--to", "ou")
	has("outra/Animes/Letra S/Show.tar.enc", "outra/Animes/Letra S/Show.part2.tar.enc")
	run("", "já está em outra:Animes", "Letra S/Show.tar.enc", "--to", "outra:Animes/")
	run("", "movido(s) para conta:Animes", "outra:Animes/Letra S/Show.tar.enc", "--to", "conta") // not conta2
	has("conta/Animes/Letra S/Show.tar.enc")
	run("1 de 2 não foram movidos", "✗ Letra T/Nada.tar.enc: ", "Letra T/Nada.tar.enc", "Letra T", "--to", "conta2", "--no-trash")
	has("conta2/Animes/Letra T/Um.tar.enc", "conta2/Animes/Letra T/Dois.tar.enc")
}
