package cli

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/config"
)

func TestRemotesCommands(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone indisponível")
	}
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	one, two := ":local:"+t.TempDir(), ":local:"+t.TempDir()
	run := func(want string, args ...string) {
		t.Helper()
		var out strings.Builder
		root := NewRootCmd(nil)
		root.SetArgs(args)
		root.SetOut(&out)
		root.SetErr(&out)
		if err := root.Execute(); err != nil || !strings.Contains(out.String(), want) {
			t.Errorf("anicli %q: %v, %q, want %q", args, err, out.String(), want)
		}
	}
	saved := func(want ...string) {
		t.Helper()
		if s, err := config.Load(); err != nil || !slices.Equal(s.Remotes(), want) {
			t.Errorf("saved %q, %v, want %q", s.Remotes(), err, want)
		}
	}
	run("remotes add", "remotes")
	run("Padrão: "+one, "remotes", "add", one)
	run("agora faz parte", "remotes", "add", two+"/ainda não existe")
	run("não respondeu", "remotes", "add", "semconfig-xyz:Animes")
	saved(one, two+"/ainda não existe", "semconfig-xyz:Animes")
	run("não faz mais parte", "remotes", "rm", "semconfig-xyz:Animes")
	run("O sync continua em "+one+"/.anicli", "remotes", "default", two+"/ainda não existe")
	saved(two+"/ainda não existe", one)
	run("* "+two, "remotos")
	run("livres", "remotos")
	run("", "config", "set", "default_remote", one) // typed: changes places
	saved(one, two+"/ainda não existe")
	run("", "config", "set", "extra_remotes", two)
	saved(one, two)

	for _, on := range []string{"", "false", "true"} { // on unless it says otherwise
		if on != "" {
			run("", "config", "set", "player_first", on)
			run("", "config", "set", "sound", on)
		}
		if s, err := config.Load(); err != nil || s.PlayerFirst != (on != "false") || s.Sound != (on != "false") {
			t.Errorf("%q: player_first %v, sound %v, %v", on, s.PlayerFirst, s.Sound, err)
		}
	}
}
