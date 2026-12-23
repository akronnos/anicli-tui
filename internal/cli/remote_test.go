package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/transfer"
)

// remoteTest runs `anicli remote` on the remotes conta:, conta2: and outra:,
// which are folders of root.
type remoteTest struct {
	t    *testing.T
	root string
	out  strings.Builder // of the last run
}

func newRemoteTest(t *testing.T) *remoteTest {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone indisponível")
	}
	for _, env := range []string{"ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR", "ANICLI_CACHE_DIR"} {
		t.Setenv(env, t.TempDir())
	}
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	r, conf := &remoteTest{t: t, root: t.TempDir()}, ""
	for _, name := range []string{"conta", "conta2", "outra"} {
		dir := filepath.Join(r.root, name)
		if err := os.MkdirAll(filepath.Join(dir, "Animes"), 0o755); err != nil {
			t.Fatal(err)
		}
		conf += fmt.Sprintf("[%s]\ntype = alias\nremote = %s\n", name, dir)
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(r.root, "rclone.conf"))
	if err := os.WriteFile(filepath.Join(r.root, "rclone.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *remoteTest) has(files ...string) {
	r.t.Helper()
	for _, p := range files {
		if _, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(p))); err != nil {
			r.t.Error(err)
		}
	}
}

func (r *remoteTest) save(s config.Settings, remotes ...string) {
	r.t.Helper()
	s.DefaultRemote, s.ExtraRemotes = remotes[0], remotes[1:]
	if err := config.Save(s); err != nil {
		r.t.Fatal(err)
	}
}

func (r *remoteTest) run(wantErr, want string, args ...string) {
	r.t.Helper()
	r.out.Reset()
	cmd := NewRootCmd(nil)
	cmd.SetArgs(append([]string{"remote"}, args...))
	cmd.SetOut(&r.out)
	cmd.SetErr(&r.out)
	err := cmd.ExecuteContext(r.t.Context())
	if (err != nil) != (wantErr != "") || err != nil && !strings.Contains(err.Error(), wantErr) || !strings.Contains(r.out.String(), want) {
		r.t.Errorf("%q: %v, %q, want %q and %q", args, err, r.out.String(), wantErr, want)
	}
}

func TestRemoteMove(t *testing.T) {
	r := newRemoteTest(t)
	put := func(p string) {
		t.Helper()
		p = filepath.Join(r.root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("conteúdo"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(wantErr, want string, args ...string) {
		t.Helper()
		r.run(wantErr, want, append([]string{"move"}, args...)...)
	}
	has, save := r.has, func(remotes ...string) { r.save(config.Settings{}, remotes...) }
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

func TestRemoteJoin(t *testing.T) {
	r := newRemoteTest(t)
	t.Setenv(config.EnvPasswordVar, "")
	r.save(config.Settings{}, "conta:Animes")
	r.run("senha", "", "join", "Show.tar.enc")
	r.save(config.Settings{DefaultPassword: "segredo"}, "conta:Animes")
	add := func(name string) {
		t.Helper()
		src := filepath.Join(t.TempDir(), "Show")
		if err := errors.Join(os.Mkdir(src, 0o755), os.WriteFile(filepath.Join(src, name), []byte(name), 0o644)); err != nil {
			t.Fatal(err)
		}
		plan, err := transfer.BuildLocalPlan([]string{src})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: "conta:Animes", Password: "segredo"}, archive.IfExistsAdd); err != nil {
			t.Fatal(err)
		}
	}
	add("ep1.mkv")
	add("ep2.mkv")
	r.has("conta/Animes/Letra S/Show.part2.tar.enc")
	r.run("adicione outro", "", "join", "Show.tar.enc", "--to", "conta2")
	r.run("1 de 2 não foram juntados", "✓ Show.tar.enc: Show.tar.enc agora é um arquivo só", "join", "Show.tar.enc", "Nada.tar.enc")
	r.run("", "já é um arquivo só", "juntar", "Letra S/Show.tar.enc")

	r.save(config.Settings{DefaultPassword: "outra"}, "conta:Animes", "conta2:Animes")
	add("ep3.mkv")
	t.Setenv(config.EnvPasswordVar, "segredo")
	r.run("", "em conta2:Animes", "join", "conta:Animes/Letra S/Show.tar.enc", "--to", "conta2")
	r.has("conta2/Animes/Letra S/Show.tar.enc")
	r.run("", "", "peek", "Show.tar.enc")

	// Only its name was left to do.
	dir := filepath.Join(r.root, "conta2", "Animes", "Letra S")
	if err := os.Rename(filepath.Join(dir, "Show.tar.enc"), filepath.Join(dir, "Show.part5.tar.enc")); err != nil {
		t.Fatal(err)
	}
	r.run("", "agora é um arquivo só", "join", "Show.tar.enc")
	r.has("conta2/Animes/Letra S/Show.tar.enc")
}
