package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/transfer"
)

// ifExistsFlags is what an upload command does about a container that is
// already on the remote.
type ifExistsFlags struct {
	value string
	skip  bool
}

func (f *ifExistsFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.value, "if-exists", string(archive.IfExistsAdd), "Se o contêiner já existir no remoto: add (enviar só o que falta), replace (substituir tudo) ou skip (pular)")
	cmd.Flags().BoolVar(&f.skip, "skip-existing", false, "O mesmo que --if-exists skip")
}

func (f *ifExistsFlags) resolve(cmd *cobra.Command) (archive.IfExists, error) {
	v, err := archive.ParseIfExists(f.value)
	if err != nil {
		return "", fmt.Errorf("--if-exists: %w", err)
	}
	if f.skip {
		if cmd.Flags().Changed("if-exists") && v != archive.IfExistsSkip {
			return "", errors.New("use --if-exists ou --skip-existing, não os dois")
		}
		v = archive.IfExistsSkip
	}
	return v, nil
}

// printUpload says how an upload ended.
func printUpload(res transfer.StreamResult) {
	switch {
	case res.Skipped && res.AddedTo != "":
		fmt.Printf("Nada a enviar: %s já tem os %d arquivo(s)\n", res.RemoteTarget, res.FilesPresent)
		if res.CoversLeft > 0 {
			fmt.Printf("%d capa(s) nova(s) vão quando houver mais o que enviar\n", res.CoversLeft)
		}
		return
	case res.Skipped:
		fmt.Printf("Pulado (já existe): %s\n", res.RemoteTarget)
		return
	}
	speed := 0.0
	if s := res.Duration.Seconds(); s > 0 {
		speed = float64(res.CipherBytes) / s
	}
	sent := fmt.Sprintf("%s em %s • média %s", transfer.FormatBytes(res.CipherBytes), transfer.FormatElapsed(res.Duration), transfer.FormatSpeed(speed))
	if res.SameMD5 {
		sent += " • MD5 conferido"
	}
	if res.AddedTo == "" {
		fmt.Printf("Concluído: %s (%s)\n", res.RemoteTarget, sent)
		return
	}
	fmt.Printf("Adicionado(s) %d arquivo(s) a %s, em %s (%s)\n", res.FilesCount, res.AddedTo, res.ContainerName, sent)
	if res.FilesPresent > 0 {
		fmt.Printf("%d arquivo(s) já estava(m) lá\n", res.FilesPresent)
	}
}
