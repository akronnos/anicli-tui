# aniCLI — Cliente CLI + TUI para Anitsu Cloud

Port de alta velocidade do **AniGUI** para terminal (CLI + TUI responsiva em PT-BR com suporte a terminais estreitos **9:20**, como Termux), escrito em Go.

## Recursos

- **TUI interativa responsiva (9:20 + desktop)**: 8 abas (`[1] Acervo`, `[2] Buscar`, `[3] Catálogo`, `[4] MAL`, `[5] Listas`, `[6] Remoto`, `[7] Transf.`, `[8] Config.`) com suporte a telas a partir de 36 colunas (inclusive com teclado virtual aberto em `36×14`), navegação `hjkl`/setas e mouse/toque.
  - **Memória de navegação e atalhos de localização**: voltar (`Bksp`/`←`/`h`) no Acervo ou Remoto reposiciona o cursor na pasta recém-saída; `o`/`O` abre diretamente a pasta/local exato de itens em Buscar, Catálogo, MAL, Listas, Acervo e no Gerenciador de Seleção (`e`).
- **Autenticação Anitsu (Discord OAuth2 PKCE)**: callback automático em `http://localhost:3000/auth/callback` com **fallback manual** (colar URL de retorno ou `code`) para SSH, WSL2 e Termux, e renovação automática de sessão.
- **Upload stream criptografado para Google Drive via `rclone` (zero disco)**:
  - Pipeline otimizado: downloads HTTP/1.1 multi-conexão em **buffer circular limitado em RAM** (`64 MiB` padrão) → `tar` sem compressão com **índice PAX embutido (`ANICLI-IDX-V1`)** → **OpenSSL AES-256-CBC/PBKDF2** (`.tar.enc`) → `rclone rcat --size <exato> --drive-chunk-size 64M`.
  - Compatível diretamente com `openssl enc -d -aes-256-cbc -pbkdf2` e com `anicli decrypt`.
- **Remoto: Espiar (`peek`) e Restauração Total/Parcial (`restore`)**:
  - Acesso aleatório AES-256-CBC em arquivos `.tar.enc` no remoto (`rclone serve http` via HTTP Range com fallback `rclone cat`): leitura instantânea ($O(1)$) em contêineres com índice PAX embutido ou busca esparsa de cabeçalhos `tar` (~8 KiB/entrada), cache local de índices em disco (sem gravar senhas ou chaves), filtro e extração seletiva por pasta/arquivo/glob (`--only`) com leituras agrupadas.
- **Integração MyAnimeList (`anicli mal` / aba `4MAL`)**:
  - OAuth2 PKCE + cruzamento multi-camada entre sua lista MAL, títulos alternativos Jikan e índice ao vivo de pastas na nuvem Anitsu (`cloud_folders.json`): identifica correspondências por MAL ID, título/Romaji e séries/temporadas/OVAs/filmes da mesma franquia, exibe badges em Buscar/Catálogo e permite editar status, nota e episódios direto pelo app (`m` ou `anicli mal update`).
- **Inspeção de Vídeo e Tamanho (`anicli inspect` / `anicli size`)**:
  - Analisa contêineres MKV/MP4 via HTTP Range (`ffprobe` + parser nativo MKV/EBML em Go) exibindo codecs, faixas de áudio/legendas, bit-depth/HDR e nota de qualidade `0–100` (`S`–`F`), além de calcular tamanho de pastas e estimativa `.tar.enc` sem baixar os arquivos.
- **Estrutura de pastas preservada (LCA) e Capas (`cover.jpg`)**: mantém a primeira pasta comum no topo entre todos os arquivos selecionados — tanto em downloads locais quanto **dentro** do contêiner `.tar.enc` (mesmo quando `--container` é personalizado) — e baixa/embute capas do catálogo automaticamente.
- **Downloads otimizados, resiliência e métricas**:
  - Múltiplos arquivos simultâneos + HTTP Range via `WriteAt` direto em `.part` (retomada segura, sem concatenação pós-download), watchdog de ociosidade (`25s`) com reconexão automática e backoff, além de exibição em tempo real da velocidade (janela deslizante de `30s`), tempo decorrido (`Tempo`) e média (`Méd`) em downloads, streams e restaurações.
- **Listas e Senhas flexíveis**: criação/edição de listas (`--list`, `--per-entry`), suporte a `ANICLI_PASSWORD`, `--password-stdin`, `--ask-password`, senha padrão salva em `0600` (`anicli config set-password`) ou prompt mascarado.
- **Benchmarks e Calibração (`anicli bench`)**: suíte Go em `benchmarks/` + benchmark offline sintético e `--live` no Anitsu/rclone para calibrar `threads` e `drive_chunk_size` (com `anicli config reset` para restaurar os padrões).

## Requisitos e Compilação

- **Go** `1.27+` (para compilar a partir do código-fonte)
- **`rclone`** no `PATH` (necessário para `stream`, `remote`, restauração remota e benchmark `--live` de upload)
- **`ffprobe`** (opcional; `inspect` possui parser nativo MKV em Go como fallback) e **`openssl`** (opcional, caso queira extrair `.tar.enc` manualmente fora do `anicli`)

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
./anicli config show
./anicli config reset                  # restaura threads/buffers/chunk padrão

# Navegar e buscar (catálogo local com títulos alternativos + nuvem Anitsu)
./anicli ls "Animes/Letra R/Re-Zero"
./anicli search "re:zero"
./anicli catalog --refresh

# Inspecionar vídeo (codecs, áudio, legendas, specs + nota de qualidade 0–100) sem baixar
./anicli inspect "Animes/Letra R/Re-Zero"
./anicli inspect "Animes/Letra R/Re-Zero/ep01.mkv" --json

# Calcular tamanho total de vídeos/pastas/listas na nuvem (sem baixar arquivos)
./anicli size "Animes/Letra R/Re-Zero"
./anicli size --list fila

# Integração MyAnimeList (OAuth2 PKCE — crie um Client ID grátis em myanimelist.net/apiconfig)
./anicli mal login
./anicli mal status
./anicli mal list --status plan_to_watch --available-only
./anicli mal list --refresh            # atualiza catálogo Jikan e índice de pastas da nuvem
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

# Inspecionar/extrair contêiner (.tar.enc) local ou remoto com decrypt
./anicli decrypt Re-Zero.tar.enc --list
./anicli decrypt Re-Zero.tar.enc --only "Re-Zero/Season 2" --out ./restaurado
./anicli decrypt Re-Zero.tar.enc --out ./restaurado
# Ou direto do Google Drive via pipe:
rclone cat gdrive:Animes/Re-Zero.tar.enc | ANICLI_PASSWORD="sua-senha" ./anicli decrypt - --out ./restaurado
# Ou com OpenSSL + tar padrão em qualquer máquina:
openssl enc -d -aes-256-cbc -pbkdf2 -in Re-Zero.tar.enc | tar -xf -
```

## TUI: Atalhos principais

| Tecla | Ação |
|---|---|
| `1`–`8` / `Tab` | Alternar entre abas (`Acervo`, `Buscar`, `Catálogo`, `MAL`, `Listas`, `Remoto`, `Transf.`, `Config.`) |
| `↑↓` / `j k` / `PgUp PgDn` | Mover cursor / rolar listas e modais |
| `Enter` / `→` / `Bksp` / `←` | Entrar na pasta (ou abrir no Acervo) / voltar restaurando cursor na pasta anterior |
| `Espaço` / `a` / `c` / `e` | Marcar item / marcar tudo / limpar seleção / abrir Gerenciador de Seleção |
| `o` / `O` | Abrir local exato da pasta/arquivo no Acervo (ou buscar no Anitsu em `MAL`, se ausente) |
| `/` ou `Ctrl+F` / `f` | Busca global / filtrar na aba atual (`f`) |
| `i` / `z` / `m` | Inspecionar vídeo + nota / calcular tamanho / editar status no MAL |
| `d` / `s` / `v` / `w` | Baixar local / Stream `.tar.enc` / baixar só capas / salvar lista |
| `p` / `r` / `g` *(aba Remoto)* | Espiar `.tar.enc` / restaurar (total ou parcial) / trocar pasta remota rclone |
| `p` / `x` / `c` *(aba Transf.)* | Pausar-retomar / cancelar / limpar concluídas |
| `?` / `Esc` / `q` | Ajuda completa / limpar filtro ou fechar modal / sair |

## Benchmarks

```bash
# Benchmark offline rápido via CLI
./anicli bench --size-mb 32

# Benchmark live (Anitsu + Google Drive, limpa arquivo temporário automaticamente)
./anicli bench --live --file "Animes/Letra R/Re-Zero/ep01.mkv" --remote gdrive:Animes --apply

# Benchmark apenas de upload rclone com amostra customizada
./anicli bench --live --skip-offline --upload-mb 64 --remote gdrive:Animes

# Microbenchmarks Go detalhados
go test -run='^$' -bench=. -benchmem ./benchmarks/...
```

## Testes

```bash
go vet ./... && go test -race ./...
```
