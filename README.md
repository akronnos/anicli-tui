# aniCLI — Cliente CLI + TUI para Anitsu Cloud

Port de alta velocidade do **AniGUI** para terminal (CLI + TUI responsiva em PT-BR com suporte a terminais estreitos **9:20**, como Termux), escrito em Go.

## Recursos

- **TUI interativa responsiva (9:20 + desktop)**: suporte a telas estreitas a partir de 36 colunas (abas compactas, linhas em 2 níveis, teclado `hjkl`/setas e toque/mouse).
- **Autenticação Anitsu (Discord OAuth PKCE)**: callback automático em `http://localhost:3000/auth/callback` com **fallback manual** (colar URL de retorno ou `code`) para SSH, WSL2 e Termux, além de renovação automática de sessão.
- **Upload stream criptografado para Google Drive via `rclone` (zero disco)**:
  - Pipeline otimizado: HTTP Range paralelo em **buffer circular limitado em RAM** → `tar` sem compressão → **OpenSSL AES-256-CBC/PBKDF2** (`.tar.enc`) → `rclone rcat --size <exato> --drive-chunk-size 128M`.
  - Compatível diretamente com `openssl enc -d -aes-256-cbc -pbkdf2` e com o comando embutido `anicli decrypt`.
- **Estrutura de pastas preservada (LCA)**: mantém a primeira pasta comum no topo entre todos os arquivos selecionados — tanto em downloads locais quanto **dentro** do contêiner `.tar.enc` (mesmo quando `--container` é personalizado).
- **Capas automáticas (`cover.jpg`)**: inclui a capa do catálogo junto aos animes baixados/transmitidos (configurável) e oferece modo dedicado `anicli covers`.
- **Listas de download em texto simples**: crie/gerencie listas na TUI ou via `anicli list`, baixe localmente ou transmita combinado (`--list`) ou em contêineres individuais (`--per-entry`).
- **Downloads locais otimizados**: múltiplos arquivos simultâneos + conexões HTTP Range gravando em paralelo via `WriteAt` direto em um único `.part` (sem etapa extra de concatenação), com retomada segura.
- **Senhas flexíveis**: `ANICLI_PASSWORD`, `--password-stdin`, `--ask-password`, senha padrão salva com permissão `0600` (`anicli config set-password`), ou prompt mascarado.
- **Benchmarks de velocidade**: suíte Go em `benchmarks/` + comando `anicli bench` (sintético offline e `--live` opcional para calibrar threads e `--drive-chunk-size`).

## Compilação

```bash
go build -o anicli ./cmd/anicli
```

Cross-compile para Android/Termux (ARM64):

```bash
GOOS=linux GOARCH=arm64 go build -o anicli-arm64 ./cmd/anicli
```

## Uso rápido

```bash
# Abrir a interface interativa (TUI)
./anicli

# Autenticar no Anitsu (Discord OAuth + fallback manual)
./anicli login
./anicli status

# Configurar caminho remoto padrão e senha padrão (arquivo 0600)
./anicli config set default_remote gdrive:Animes
./anicli config set-password

# Buscar no catálogo local (ignora acentos e pontuação)
./anicli search "re:zero"

# Inspecionar vídeo (codecs, áudio, legendas, specs + nota de qualidade 0–100) sem baixar o arquivo
./anicli inspect "Animes/Letra R/Re-Zero"
./anicli inspect "Animes/Letra R/Re-Zero/ep01.mkv" --json

# Calcular tamanho total de vídeos/pastas/listas na nuvem (sem baixar arquivos)
./anicli size "Animes/Letra R/Re-Zero"
./anicli size --list fila

# Integração MyAnimeList (OAuth2 PKCE — crie um Client ID grátis em myanimelist.net/apiconfig)
./anicli mal login
./anicli mal status
./anicli mal list --status plan_to_watch --available-only
./anicli mal export minha-ptw --status plan_to_watch
./anicli mal stream --status plan_to_watch --per-entry --skip-existing
./anicli mal update "Re:Zero" --status watching --episodes 12 --score 9

# Download local (preserva primeira pasta comum + cover.jpg)
./anicli download "Animes/Letra R/Re-Zero"

# Stream criptografado zero-disco para Google Drive (.tar.enc)
ANICLI_PASSWORD="sua-senha" ./anicli stream "Animes/Letra R/Re-Zero"
./anicli stream --container MeuBackup "Animes/Letra R/Re-Zero"

# Listar, espiar (peek) e restaurar total/parcialmente arquivos .tar.enc do remoto
./anicli remote ls
./anicli remote peek Re-Zero.tar.enc
./anicli remote restore Re-Zero.tar.enc --only "Re-Zero/Season 2" --out ./restaurado
./anicli remote restore Re-Zero.tar.enc --out ./restaurado

# Criar e usar listas de download
./anicli list create fila "Animes/Letra R/Re-Zero" "Animes/0-9/86 Eighty-Six"
./anicli download --list fila
./anicli stream --list fila             # 1 contêiner combinado
./anicli stream --list fila --per-entry # 1 contêiner por item da lista

# Baixar apenas capas
./anicli covers --list fila

# Descriptografar e extrair um contêiner (.tar.enc)
./anicli decrypt Re-Zero.tar.enc --out ./restaurado
# Ou direto do Google Drive via pipe:
rclone cat gdrive:Animes/Re-Zero.tar.enc | ANICLI_PASSWORD="sua-senha" ./anicli decrypt - --out ./restaurado
# Ou com OpenSSL + tar padrão em qualquer máquina:
openssl enc -d -aes-256-cbc -pbkdf2 -in Re-Zero.tar.enc | tar -xf -
```

## Benchmarks

```bash
# Benchmark offline rápido via CLI
./anicli bench --size-mb 32

# Benchmark live (Anitsu + Google Drive, limpa arquivo temporário automaticamente)
./anicli bench --live --file "Animes/Letra R/Re-Zero/ep01.mkv" --remote gdrive:Animes --apply

# Microbenchmarks Go detalhados
go test -run='^$' -bench=. -benchmem ./benchmarks/...
```

## Testes

```bash
go test -race ./...
```
