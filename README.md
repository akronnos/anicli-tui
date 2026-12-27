# aniCLI — Cliente CLI + TUI para Anitsu Cloud

Port de alta velocidade do **AniGUI** para terminal (CLI + TUI responsiva em PT-BR com suporte a terminais estreitos **9:20**, como Termux), escrito em Go.

## Recursos

- **TUI interativa responsiva (9:20 + desktop)**: 9 abas (`1 Acervo`, `2 Buscar`, `3 Catálogo`, `4 MAL`, `5 Listas`, `6 Remoto`, `7 Local`, `8 Transf.`, `9 Config.`; rótulos encurtam conforme a largura) com suporte a telas a partir de 36 colunas (inclusive teclado virtual em `36×14`), navegação `hjkl`/setas, modal de texto completo (`I`) para nomes longos em telas estreitas e mouse/toque.
  - **Memória de navegação e atalhos de localização**: voltar (`Bksp`/`←`/`h`) no Acervo, Remoto ou Local reposiciona o cursor na pasta recém-saída; `o`/`O` abre diretamente a pasta/local exato em Buscar, Catálogo, MAL, Listas, Acervo e no Gerenciador de Seleção (`e`).
- **Autenticação Anitsu + suporte público ao World Cloud (`cloud.worldsub.workers.dev`)**: Discord OAuth2 PKCE com fallback manual para Anitsu, mais integração completa com o catálogo **World Fansub / World Cloud** (sem necessidade de login; atalho `W` na tela inicial, pasta virtual `World Cloud (worldsub)` no `Acervo`, busca unificada `[WORLD]` em `Buscar`/`Catálogo`/MAL, download Range, inspeção e stream `.tar.enc` direto para Drive via URLs `cloud.worldsub.workers.dev/0:/...` ou `worldsub:/0:/...`).
- **Upload stream criptografado para Google Drive via `rclone` (zero disco)**:
  - Pipeline otimizado: downloads HTTP/1.1 multi-conexão (ou arquivos locais / Nyaa / remoto reempacotados) em **buffer circular limitado em RAM** (`64 MiB` padrão) → `tar` sem compressão com **índice PAX embutido (`ANICLI-IDX-V1`)** → **OpenSSL AES-256-CBC/PBKDF2** (`.tar.enc`) → `rclone rcat --size <exato> --drive-chunk-size 64M`.
  - **Nomenclatura e organização no Drive**: por padrão gera o nome do contêiner a partir do **nome do anime/pasta sem espaços** (`_` no lugar de espaços, ex.: `No Game No Life` → `No_Game_No_Life.tar.enc`) dentro da estrutura do Anitsu (`0-9`, `Letra A`–`Letra Z`, ou `--flat`), preservando dentro do arquivo a pasta original do anime/temporadas. Compatível com `openssl enc -d -aes-256-cbc -pbkdf2` e `anicli decrypt`.
  - **Completar um backup sem reenviar tudo**: se o contêiner já existe no Drive, só o que falta é enviado, num arquivo ao lado (`No_Game_No_Life.part2.tar.enc`), e nada do que já estava lá é tocado. Listar, espiar, tocar e restaurar tratam as partes como um contêiner só. `--if-exists replace` substitui tudo, `--if-exists skip` pula, e `J` [junta as partes](#juntar-em-um-arquivo-só) em um arquivo só (veja [Contêineres em partes](#contêineres-em-partes)).
  - **Ver o que um envio vai fazer antes de começar**: a janela de envio (`s`) diz se o contêiner já existe e em qual remoto, quantos arquivos vão e quanto isso dá, e o que se perde ao substituir (veja [Antes de enviar](#antes-de-enviar)).
  - **Conferido na chegada**: o MD5 de cada envio é comparado com o do que o Google Drive recebeu. O que chega com defeito é apagado e enviado de novo sozinho. [Como funciona](#envios-conferidos).
- **Assistir em players externos (`anicli play` / tecla `P`)**:
  - Servidor HTTP local com token aleatório nas URLs, **busca (HTTP Range)** e **playlist M3U** que entrega vídeos de **todas as fontes** — Anitsu Cloud, World Cloud, arquivos locais, remotos `rclone`, entradas de contêineres `.tar.enc` (descriptografia AES sob demanda com busca instantânea) e torrents do Nyaa (download sob demanda priorizando o trecho que o player pede) — para **mpv, VLC, IINA, Celluloid, MX Player, mpv-android, Just Player** etc.
  - Detecta o player automaticamente (no Termux abre o app de vídeo do Android via intent, com a playlist dos próximos episódios), aceita comando próprio (`player_cmd`, com `{url}`, `{mime}`, `{title}`) e libera a rede local com `--lan` / `player_bind lan` para assistir na TV/celular. Nada é gravado em disco, exceto o cache temporário de torrents, apagado ao parar; o trecho recém-servido fica em RAM, para trocas de legenda/áudio sem travar.
- **Biblioteca no celular e na TV (`anicli library` / tecla `B`)**:
  - Pasta de rede (**SMB** e **WebDAV**) só de leitura, com senha e endereço fixo: apps como mpvRex, Kodi, Infuse ou nPlayer navegam no Anitsu, no World Cloud, no **backup** (cada `.tar.enc` aparece como uma pasta comum), nas listas (torrents incluídos) e nos baixados, e tocam direto da fonte, um episódio atrás do outro (veja [Biblioteca no celular e na TV](#biblioteca-no-celular-e-na-tv)).
- **Upload local (`anicli upload` / `[7] Local`) e Fontes Mistas com posicionamento (`=> destino`)**:
  - Envia pastas/arquivos locais diretamente para `.tar.enc` (`anicli upload` ou `U`/`7`), ou combina itens **Anitsu**, **Locais**, **Remoto** (`remote:<arq.tar.enc>|<subcaminho>`) **Nyaa** (`nyaa:<fonte>|<subcaminho>`) e **AnimeTosho** (`tosho:<id>|<subcaminho>`) no mesmo lote/lista.
- **Personalização completa de layout de contêiner/pastas**:
  - Permite definir subpasta/nome de destino por item (`<alvo> => <subcaminho>`), criar novas pastas (`n` no editor de Layout / `mkdir:<pasta>` / `--mkdir`), renomear pastas ou arquivos (`r` / `--rename antiga=nova`), desaninhar níveis (`u` / `--unwrap`), agrupar tudo sob uma pasta raiz (`W` / `--wrap`), e gerenciar pastas diretamente no `[7] Local` e `[6] Remoto` (`n` nova pasta, `R` renomear).
  - Visualizador em árvore interativo (**Seleção (`e`) → `L` / `Tab`** ou **`Ctrl+L`** nos modais de Download e Stream `.tar.enc`) com prévia do nome final e pasta do lote.
- **Integração Nyaa / BitTorrent (`anicli nyaa` / `N` ou `t` em Buscar)**:
  - Busca, inspeção (`peek`), download local e streaming direto para `.tar.enc` a partir de ID/URL/magnet/`.torrent`, com seleção parcial de arquivos (`-i`/`--select`), `--stage-first` em `temp_dir`, controle de `--seed-ratio` e perfil de rede conservador (prioridade TCP com DHT passivo sob demanda para evitar sobrecarga de NAT/conntrack ao encerrar ou cancelar).
  - Downloads retomam de onde pararam: o que já foi baixado fica em `<destino>/.anicli-torrents/<infohash>` quando o download é cancelado ou falha (apagado ao concluir, ou após 7 dias sem uso). Arquivos que já estão no destino com o mesmo tamanho são pulados (`--force` baixa de novo), e os metadados obtidos de peers por magnet ficam em cache. O stream direto apaga cada arquivo do disco assim que ele é enviado, ocupando cerca de dois arquivos em vez do lote inteiro.
  - Se os peers somem no meio (a rede caiu, a pausa foi longa), o aniCLI chama de novo os que já conhecia, sem esperar a próxima consulta ao tracker, que pode levar meia hora. Vale para baixar, enviar e assistir. Uma conexão que morre sem aviso é notada em uns 20 s, ou na hora se foi o computador que dormiu, e enquanto ninguém responde o aniCLI tenta alguns peers a cada 10 s. Enquanto isso, o que se pediu ao peer que sumiu vem dos outros. O próprio qBittorrent leva uns 2 min para desistir de uma conexão morta, e até lá não aceita outra do mesmo endereço.
- **Integração AnimeTosho (`anicli tosho` / `A` ou `Ctrl+S` em Buscar)**:
  - Busca no [animetosho.net](https://animetosho.net) — espelho de Nyaa, TokyoTosho, AniDex, nekoBT e AniTracker — pelo feed JSON oficial (`feed.animetosho.net`), sem raspar HTML; `aid:<n>` lista as releases de um anime AniDB, ★ marca as escolhas do SeaDex e `K` ordena (recentes, seeders, tamanho, antigas).
  - Releases viram alvos `tosho:<id>` (links `/view/<id>`, `/download/<id>/torrent` e os antigos `animetosho.org/view/<slug>.n<id>` também servem) e usam o mesmo motor BitTorrent do Nyaa: peek, seleção parcial, download, stream `.tar.enc`, player, tamanho, capas e listas. O `.torrent` vem do armazenamento do AnimeTosho (ou do site de origem quando ele não guarda cópia), com magnet como reserva.
  - Os links de download direto (fileditch, gofile etc.) não são usados: exigem páginas anti-robô ou tokens.
  - O feed responde em ~5–30 s a buscas novas (o Cloudflare guarda cada resposta 30 s); buscas repetidas na mesma sessão vêm do cache em memória por 10 min (`r` refaz sem cache).
- **Continuar assistindo (`anicli continuar` / tecla `W`)**: o aniCLI anota até onde você assistiu com `P`, com `anicli play` e pela biblioteca no celular ou na TV. Abre o próximo episódio com uma tecla, e uma pasta **Continuar assistindo** na biblioteca começa do episódio certo. O que você viu em outro lugar pode ser marcado à mão (`b`), e os episódios vistos ganham um ✓ nas listas. Os episódios terminados podem ir para o MyAnimeList, sempre perguntando antes. [Como funciona](#continuar-assistindo).
- **Lançamentos esperados (`anicli releases` / tecla `L`)**: uma lista do que você espera sair em BD, como a última temporada de um anime ou um filme. O aniCLI procura sozinho no Nyaa e no AnimeTosho e avisa quando sai. Enquanto não sai, diz o que já há (só o volume 1, só sem legendas…). Dali mesmo dá para baixar, enviar, assistir ou comparar. Também sugere o que esperar: o que o seu backup só tem em WEB ou DVD, e o que acabou há pouco e não está nele. [Como funciona](#lançamentos-esperados).
- **Estatísticas (`anicli stats` / tecla `H`)**: a sua lista do MAL em números (notas, horas, o que falta ver), os gêneros e estúdios de que você mais gosta, o que você assistiu em cada dia, o que há no backup e quanto foi baixado e enviado, somando todos os seus dispositivos. [O que conta](#estatísticas).
- **Fila que sobrevive ao fechar (`anicli fila`)**: downloads, streams, restaurações e capas/OST ficam guardados até terminar. Se você fecha o aniCLI antes, o próximo pergunta se quer retomá-los, e eles continuam de onde pararam. O que falha pela rede ou pelo remoto é tentado de novo sozinho. [Como funciona](#fila-que-sobrevive-ao-fechar).
- **Som ao terminar**: o terminal avisa quando uma transferência termina ou falha de vez, na TUI e nos comandos. No Android, pode vir como notificação, também com o Termux fora da tela. No Windows não há som nem aviso. [Como funciona](#som-ao-terminar).
- **Só começa se couber**: downloads, restaurações e mesclagens conferem antes o espaço do disco de destino, inclusive o do Windows no WSL. Se só uma parte cabe, você pode trazer essa parte. Os envios conferem o espaço do remoto e, com re-encode ou mesclagem, também o dos arquivos temporários. [Como funciona](#quando-não-cabe-no-disco).
- **Backup em vários remotos (`anicli remotes` / tecla `o` em `6Rem`)**: soma o espaço de outras contas ou serviços do `rclone`. Todos aparecem juntos, e cada envio vai para onde o anime já está. [Como funciona](#backup-em-vários-remotos).
- **Remoto: Espiar (`peek`), Inspecionar (`i`) e Restaurar (`restore`)**:
  - Acesso aleatório AES-256-CBC em `.tar.enc` no remoto (HTTP Range em um `rclone` local, com fallback `rclone cat`): leitura instantânea ($O(1)$) via índice PAX embutido ou busca esparsa de cabeçalhos `tar`, cache local de índices em disco (sem gravar senhas), adição de entradas remotas à seleção (`+`/`s` no Peek) e extração seletiva por pasta/arquivo/glob (`--only`).
  - **Leitura contínua**: o que é lido em sequência (o contêiner inteiro, um episódio, o que o player toca) vem em um pedido só, que no Google Drive ocupa a banda toda: 57 MB/s, contra 17–19 MB/s em blocos de 8 MiB, quatro por vez (medido em 12/2026). Se a conexão cair, segue de onde parou.
  - Restaurar de novo, mesmo o contêiner inteiro, pula os arquivos que o destino já tem com o mesmo tamanho; `--force` baixa todos. Um arquivo só recebe o nome final quando está completo (antes disso é `.part`).
  - **Inspeção de Vídeo Remoto (`i` em `6Rem`/Peek/Seleção e `anicli inspect`)**: analisa metadados de vídeo/áudio/legendas e nota de qualidade sem baixar o contêiner inteiro tanto em `remote:<arq.tar.enc>|<entrada>` quanto em arquivos não criptografados no remoto (`gdrive:...`).
- **Re-encode opcional com FFmpeg e Staging remoto (`--reencode`, `--temp-remote`)**:
  - Transcodificação opcional (H.265/CRF configurável via `--vcodec`, `--crf`, `--preset`, `--acodec`, `ffmpeg_skip_same_codec`, `ffmpeg_skip_codecs`, `--force-reencode`) em downloads, streams, uploads, restaurações e torrents, lendo entradas remotas/.tar.enc/torrent via HTTP Range local (`--http-input`) e com suporte a `--temp-remote` para staging em lotes grandes.
  - Os presets `ultrafast`…`placebo` valem para qualquer encoder: viram os números do SVT-AV1 (`medium` = 8), `p1`–`p7` do NVENC, os nomes do QSV e `speed`/`balanced`/`quality` do AMF; um preset próprio do encoder (ex.: `p5`, `6`) passa como está. O `--crf` vira o controle de qualidade constante dos encoders de hardware (`-cq` no NVENC, `-global_quality` no QSV, QP no VA-API e AMF). Com o libx265, as threads limitam o pool de trabalho do x265 (`pools`), e legendas de texto de MP4 (`mov_text`) viram SubRip no `.mkv`.
  - Re-encode só fica se valer a pena: um vídeo já comprimido com bitrate baixo pode sair maior (e sempre perde qualidade). Se o re-encode não ficar ao menos 5% menor que o original, o `.mkv` recebe o vídeo original copiado como está (áudio e legendas seguem a configuração). `--force-reencode` mantém o re-encode mesmo assim.
  - Áudio (`--acodec`) é decidido faixa a faixa: uma faixa já no codec de destino (com `ffmpeg_skip_same_codec`), uma faixa com perdas quando o destino é sem perdas (ex.: AAC → FLAC), ou uma faixa com perdas cujo bitrate não ficaria ao menos 5% menor (ex.: E-AC3 5.1 a 224k → Opus, que usa 320k em 5.1; o `-b:a` dos argumentos extras conta) é copiada como está. Se o vídeo é pulado e todas as faixas seriam copiadas, o arquivo fica como veio. Com o vídeo copiado, se a conversão deixar o arquivo maior (faixas cujo bitrate o Matroska não informa), o áudio original fica. No `libopus`, faixas 5.1 de AC3/E-AC3/DTS (e outros layouts que ele recusa) viram o layout mais próximo que ele aceita, em vez de falhar. `--force-reencode` converte todas as faixas.
- **Juntar vídeo, áudio e legendas de arquivos diferentes (`anicli mux` / tecla `M`)**:
  - Pega o vídeo de uma fonte, a dublagem de outra e as legendas de uma terceira e grava um `.mkv` por episódio, **sem re-encodar** (cópia das faixas com FFmpeg). Cada fonte pode ser de qualquer tipo: Anitsu, World Cloud, Nyaa, AnimeTosho, entradas de `.tar.enc`, pastas locais (inclusive `.ass`/`.srt` soltos) e remotos `rclone`.
  - `mux download` salva em qualquer pasta (`-o`); `mux stream` envia direto para o Drive como `.tar.enc`. Episódios são casados por temporada e número, e o que não tem par é listado em vez de adivinhado.
  - **Sincronia automática**: o atraso de cada episódio é medido comparando o áudio das fontes com o do vídeo (até uma dublagem contra o original), e episódios de cortes diferentes ficam de fora, com o minuto em que a sincronia muda.
  - **Predefinições** guardam quais faixas tirar de cada fonte; `dual` já vem pronta (áudio japonês do vídeo, português da outra fonte e as legendas das duas), e na TUI só resta escolher os dois itens.
- **Comparar fontes (`anicli compare` / tecla `F`)**: mostra o que cada versão de um anime oferece (vídeo, áudios, legendas, episódios, tamanho e nota), lendo um episódio de cada uma, inclusive de torrents. Também acha outras versões no Nyaa e no AnimeTosho e sugere o que juntar com o `mux`. [Como funciona](#comparar-fontes).
- **Situação do backup (`anicli backup` / tecla `D`)**: compara o que há nos `.tar.enc` com a sua lista do MyAnimeList e mostra o que você completou e não guardou, as temporadas e os episódios que faltam, e o que está guardado duas vezes, igual ou em outra versão. O que já está no backup ganha um `☁` no Acervo, no Catálogo, na busca e na aba MAL. [Como funciona](#situação-do-backup).
- **Segunda cópia do backup (`anicli backup copy` / tecla `C` em `6 Remoto`)**: copia os contêineres para um disco externo ou para outro serviço, a começar pelos animes com a sua maior nota, e confere cada um no caminho. Dá para parar e continuar outro dia. `anicli backup check` lê o que já está guardado e diz o que está com defeito. [Como funciona](#segunda-cópia-do-backup).
- **Catálogo por gênero e estúdio (`f` em `3 Catálogo` / `anicli catalog`)**: escolhe animes por gênero, estúdio, tipo, ano e nota, e mostra do que cada um trata (`I`, em qualquer aba). [Como funciona](#escolher-no-catálogo).
- **Integração MyAnimeList (`anicli mal` / aba `[4] MAL`)**:
  - OAuth2 PKCE + cruzamento multi-camada entre sua lista MAL, títulos alternativos e relações de franquia Jikan (continuações, filmes, OVAs, especiais) e o índice de pastas na nuvem (`cloud_folders.json`); inclui filtros por status (`a`/`p`/`C`/`h`/`x`/`t`), ordenação (`S`), filtro Anitsu/Local (`o`/`O`), exportação (`E`) e edição direta (`m` / `anicli mal update`).
- **Inspeção e Tamanho (`anicli inspect` / `anicli size`)**:
  - Analisa MKV/MP4 via HTTP Range (`ffprobe` + parser nativo MKV/EBML em Go) exibindo codecs, faixas, bit-depth/HDR e nota `0–100` (`S`–`F`), além de calcular tamanho combinado (Anitsu/Local/Remoto/Nyaa) e estimativa `.tar.enc` (`z`).
- **Capas (`cover.jpg`) e OST (`--ost`)**: preserva a estrutura de pastas (LCA ou `=> destino`), baixa a capa do anime, a de [cada temporada](#capa-de-cada-temporada) e a de [cada álbum da OST](#capa-de-cada-álbum) que veio sem imagem, e inclui opcionalmente faixas/pastas de OST em `<Anime>/OST/*` — ou `<Anime>/<Temporada>/OST/*` em animes multi-temporada por número de temporada ou data/ano (`--ost` / `include_ost`).
- **Capas na tela (TUI)**: mostra a capa do anime em foco no painel **Detalhes**, num cartão ao lado do título em telas estreitas (9:20; de 7 a 12 linhas, conforme a altura — some com menos de 22 linhas) e ampliada com `V` (`↑↓` ou a roda do mouse navegam como numa galeria; tocar na capa também abre). Cada célula é amostrada em 8×8 e desenhada com o bloco que melhor a representa — quadrantes (`▘▚▌`) ou oitavos (`▂▅▎▊`) — nas duas cores mais fiéis, em true color ou 256 cores: contornos com precisão de 1/8 de célula, o que conta muito em fontes de células altas. Funciona em qualquer terminal com cores, inclusive Termux, tmux e SSH. Se a fonte do terminal desenhar esses blocos com falhas, use `9 Config.` › *Desenho das capas* › Compatível (`cover_half_blocks`, só meio-blocos `▀`).
  - **Capas como foto**: em terminais que desenham imagens, a capa aparece como imagem de verdade, na resolução da tela, a partir do pôster grande (MAL 424×600 e AniList 460×647, o dobro do normal; outras origens como estão). Ao abrir, o aniCLI pergunta ao terminal o que ele suporta (leva milissegundos) e escolhe Kitty (kitty, Ghostty), iTerm2 (iTerm2, WezTerm, Termux com suporte a imagens) ou Sixel (foot, Konsole, Windows Terminal, xterm `-ti vt340`); sem suporte, as capas continuam em blocos. Enquanto a imagem é preparada (~30–130 ms), a capa aparece em blocos. A imagem só é redesenhada nas linhas que a tela reescreve (ex.: ao rolar a lista ao lado), junto com elas, numa atualização sincronizada nos terminais que a suportam. Em `9 Config.` › *Capas como foto* (`cover_graphics`): Automático, Desligado (sempre blocos) ou forçar `sixel`/`iterm2`/`kitty`.
  - **Termux**: o suporte a imagens (Sixel e iTerm2) entrou no código do Termux depois da 0.118.3 ([termux-app#2973](https://github.com/termux/termux-app/pull/2973)) e ainda não saiu numa versão do F-Droid/GitHub Releases; até lá o Termux mostra as capas em blocos. Com um build que tenha o recurso, a detecção é automática. Dentro do tmux/screen as capas ficam em blocos: eles não repassam imagens ao terminal.
  - **Origem da capa**: imagem do catálogo (Acervo, Buscar, Catálogo), `main_picture` do MAL, `cover`/`folder`/`poster`/`capa` `.jpg`/`.png` na pasta local (até dois níveis acima do episódio) ou, para `.tar.enc`/pastas do Remoto, torrents do Nyaa e pastas locais sem capa, o nome casado com o catálogo (o painel mostra qual anime foi reconhecido).
  - **Capa de cada temporada**: o catálogo só tem a capa do anime (a da primeira temporada). Para as pastas das outras (no Acervo, em Local e no Remoto) e os lançamentos `S2`, `3rd Season`… do Nyaa e do AnimeTosho, o aniCLI pergunta à API pública do AniList, sem login, quais são as continuações daquele anime: vai só o número dele no MAL, um pedido vale para todas as temporadas, e a resposta fica guardada por 14 dias. O que o AniList não conhece (extras, algumas edições especiais) aparece com a capa do anime.
    - <a id="capa-de-cada-temporada"></a>Ao baixar, enviar, restaurar com capas ou juntar faixas (`mux`), cada pasta de temporada recebe a sua (`cover.jpg` ou `cover.png`, como o AniList a tem), além da do anime, que fica na pasta dele. Uma pasta que já tem capa (`cover.jpg`, `.png` ou `.webp`, sua ou de quem lançou) fica com a que tem — só `v`, que baixa apenas as capas, e `--force` a trocam; uma temporada que o AniList não conhece fica sem, em vez de levar a de outra.
    - Num contêiner que já está no remoto, as capas que faltam (as dos álbuns também) vão junto com o próximo envio de episódios: sozinhas, elas fariam uma [parte](#contêineres-em-partes) a mais (`--if-exists replace` envia tudo de novo, com elas).
  - <a id="capa-de-cada-álbum"></a>**Capa de cada álbum da OST**: muitos álbuns da nuvem vêm sem imagem nenhuma (os de Re:Zero, por exemplo), e os players não têm o que mostrar. Ao baixar, enviar ou restaurar com capas, cada pasta de músicas sem imagem recebe um `cover.jpg`, de onde houver primeiro:
    1. uma imagem da frente que esteja perto, no mesmo álbum (`folder.jpg` ao lado de `CD1` ou `MP3`, `Scans/Front.jpg`). Encartes de duas páginas não servem;
    2. a capa daquele álbum na loja da Apple (iTunes), sem conta: vão só os nomes do anime, do álbum e do artista, e nada de pastas suas que o aniCLI não reconhece como de um anime. O aniCLI só a usa quando nome, artista, data e número de faixas não deixam dúvida. Perto de metade dos álbuns está lá (menos entre os antigos), e a resposta fica guardada por 180 dias (14 quando a loja não o tem);
    3. a da temporada dele, ou a do anime.
    - Uma pasta que já tem uma imagem, ou músicas com uma dentro, fica como está.
    - Num player que toca pela rede, a capa vai [dentro da música](#capa-dentro-das-músicas), também quando a pasta não tem nenhuma.
    - **O que você já baixou**: `v` na pasta do anime (ou só na da OST) em `7 Local`, ou `anicli covers "local:<pasta>"`, põe as capas ao lado das músicas. Baixar ou restaurar de novo também.
    - A loja aceita umas 20 perguntas por minuto. Para não atrasar uma transferência, a procura para depois de 45 s por anime (3 min no total); com `v`, depois de 3 min por anime. Os álbuns que sobram ficam com a capa da temporada ou do anime, e isso fica anotado dentro do arquivo: `v` (ou `anicli covers`) procura a deles de novo, de onde a procura parou, e troca se achar.
    - Na tela, as pastas de OST e as músicas (Acervo, Buscar, Local e Remoto) mostram a capa do anime ou da temporada, e [a do próprio álbum](#capa-do-álbum-na-tela) quando ele tem uma (em Buscar, só a do anime).
  - <a id="capa-do-álbum-na-tela"></a>**Capa do próprio álbum na tela**: no Acervo e no Remoto, um álbum que veio com imagem mostra a dele: a que está na pasta, ou perto (`Scans/Front.jpg`, a pasta do álbum ao lado de `CD1`, ou a do primeiro disco). Sem nenhuma, fica a do anime; a loja da Apple não é consultada para isso.
    - **Dentro de um contêiner**: ao espiar (`p`) uma pasta com álbuns, a capa do que está sob o cursor aparece acima da lista, com o nome do álbum e quantas músicas ele tem. `V` amplia, e `↑↓` passam pelos itens. Em pastas só de episódios, e com menos de 30 linhas (teclado do celular aberto), a lista fica com o espaço todo.
    - No Acervo, a capa do anime aparece enquanto o aniCLI olha a pasta do álbum, só quando o cursor para nela por 0,3 s, porque a nuvem recusa quem pergunta demais. As que já apareceram ficam 30 dias no cache.
  - **Fonte do Termux**: o Termux desenha os blocos com a própria fonte (`~/.termux/font.ttf`), e fontes de entrelinha grande (ex.: MesloLGL) os desenham mais baixos que a linha: cada célula fica com uma faixa em cima e outra embaixo que só mostram a cor de fundo — capas listradas e borradas. O aniCLI mede a fonte (métricas e o contorno de `█`) e a altura real da célula, e escolhe blocos e cores sabendo dessas faixas. A fonte padrão do Termux não tem o problema; fontes cujos blocos ocupam a linha inteira continuam dando o melhor resultado.
  - Carrega em segundo plano só quando o cursor para (~90 ms), reaproveita o cache em disco do `cover.jpg` e guarda 32 capas em memória. Desligue em `9 Config.` › *Exibir capas na tela* (`show_covers`).
- **Sync criptografado do aplicativo (`anicli sync` / `Y` em `5Listas`)**:
  - Sincroniza configurações, listas salvas, sessões (Anitsu/MAL), [o que você assistiu](#continuar-assistindo), os [lançamentos que você espera](#lançamentos-esperados) e as [estatísticas](#estatísticas), criptografados em AES-256-CBC, via `rclone` (`merge`, `push`, `pull`, `status`, `--conflict`, `sync_remote`). Depois do primeiro feito à mão, [acontece sozinho](#sync-automático).
- **Downloads otimizados, Listas, Senhas e Benchmarks (`anicli bench`)**:
  - HTTP Range multi-conexão com `WriteAt` direto em `.part`, watchdog de ociosidade (`25s`), janela deslizante de velocidade (`30s`), tempo e média; suporte a `ANICLI_PASSWORD`, `--password-stdin`, `--ask-password`, `anicli config set-password` (`0600`), suíte `benchmarks/` e calibração `--live`.

## Requisitos e Compilação

- **Go** `1.27+` (para compilar a partir do código-fonte)
- **`rclone`** no `PATH` (necessário para `stream`, `upload`, `remote`, `sync`, restauração remota e benchmark `--live` de upload). De preferência o 1.76 ou mais novo, que [confere os envios](#envios-conferidos) sem demora
- **`ffmpeg` / `ffprobe`** (opcionais: `inspect` possui parser nativo MKV em Go como fallback, e `ffmpeg` habilita `--reencode` e é obrigatório para `mux`) e **`openssl`** (opcional, caso queira extrair `.tar.enc` manualmente fora do `anicli`)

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

# Navegar e buscar (catálogo local com títulos alternativos + Anitsu + World Cloud sem login)
./anicli ls "Animes/Letra R/Re-Zero"
./anicli ls worldsub:
./anicli search "re:zero"
./anicli catalog --genre comédia --genre romance --score 8 --sort nota
./anicli catalog --studio ghibli --synopsis                     # um pedaço do nome basta; --genres e --studios listam todos
./anicli catalog info frieren                                   # sinopse (em inglês), gêneros, estúdio, ano e nota
./anicli catalog --worldsub --refresh

# Baixar ou transmitir direto do World Cloud sem precisar de login Anitsu
./anicli download "https://cloud.worldsub.workers.dev/0:/Seitokai%20ni%20mo%20Ana%20wa%20Aru!%20%5BTV%5D/"
./anicli stream "worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]"

# Inspecionar vídeo (Anitsu, local, .tar.enc remoto ou rclone) sem baixar o arquivo todo
./anicli inspect "Animes/Letra R/Re-Zero"
./anicli inspect "Animes/Letra R/Re-Zero/ep01.mkv" --json
./anicli inspect "remote:gdrive:Animes/Letra N/NGNL.tar.enc|Extras/NCOP.mkv"
./anicli inspect nyaa:1234567                                   # torrent: só os pedaços do cabeçalho de um episódio

# Comparar versões de um anime e escolher o que juntar
./anicli compare "Animes/Letra F/Frieren" nyaa:1234567 tosho:686871
./anicli compare "Animes/Letra F/Frieren" --search              # compara também os melhores do Nyaa/AnimeTosho
./anicli compare --query "Sousou no Frieren" --top 0            # só lista os lançamentos achados

# Situação do backup: o que falta da lista do MAL, o que está incompleto, o que está repetido ou em duas versões
./anicli backup
./anicli backup --missing --status watching
./anicli backup --status all --json

# Segunda cópia do backup, em um disco externo ou em outro serviço; o que já está lá é pulado
./anicli config set second_copy /mnt/d/Anime                    # ou "D:\Anime", ou outro:Anime
./anicli backup copy                                            # tudo: primeiro os animes com a sua maior nota
./anicli backup copy Frieren.tar.enc "Letra S"                  # só estes
./anicli backup check Frieren.tar.enc                           # lê até o fim e diz se está inteiro
./anicli backup check --second --again                          # lê de novo a segunda cópia

# Assistir no player externo (mpv/VLC/IINA; no Termux, app de vídeo do Android) com busca e playlist
./anicli play "Animes/Letra F/Frieren"                          # pasta vira playlist (ordem natural)
./anicli play --start 5 "Animes/Letra F/Frieren"                # começa no 5º episódio
./anicli play ~/Downloads/Anitsu/Frieren                        # arquivos locais
./anicli play "remote:gdrive:Animes/Letra F/Frieren.tar.enc|Frieren/Season 1"  # direto do .tar.enc
./anicli play gdrive:Videos/Filmes                              # remoto rclone sem criptografia
./anicli play nyaa:1234567                                      # torrent baixado sob demanda
./anicli play "tosho:686871|Season 1/ep01.mkv"                  # release do AnimeTosho
./anicli play --lan --url-only -l fila                          # só URLs/playlist para TV/celular na rede
./anicli play --ip tailscale0 "Animes/Letra F/Frieren"          # URLs com o IP do Tailscale (IP ou interface; implica --lan)
./anicli config set player_share_ip tailscale0                  # fixa o IP das URLs na rede (auto = rota padrão)
./anicli config set player_cmd "mpv --fs"                       # auto | none | android | comando com {url}
./anicli config set player_first false                          # transferências não vão mais devagar enquanto o player espera dados
./anicli config set song_covers false                           # músicas vão para o player como são, sem a capa do álbum dentro
./anicli config set sound false                                 # sem som quando uma transferência termina
./anicli config set auto_sync false                             # sync só quando você pedir
./anicli config set release_checks false                        # procurar lançamentos só quando você pedir

# Esperar o BD de uma temporada ou de um filme, e saber quando sair
./anicli releases add mushoku tensei 3                          # procura o nome no AniList; também mal:59193 ou o link do MAL
./anicli releases                                               # a lista: o que já saiu, e o que há por enquanto dos outros
./anicli releases show 1                                        # todos os lançamentos do 1º da lista, e como baixar cada um
./anicli releases check                                         # procura agora; só escreve se houver novidade (serve para o cron)
./anicli releases suggest                                       # o que esperar, pelo que falta no backup; `suggest add 1 3-5` espera

# Estatísticas: a lista do MAL, os seus gostos, o que você assistiu, o backup e as transferências
./anicli stats                                                  # o resumo
./anicli stats gostos                                           # ou lista, vistos, backup, transferencias, tudo; --json para outros programas

# Biblioteca (SMB e WebDAV) para o celular/TV: acervo, backup (.tar.enc abertos), listas e baixados
./anicli library                                                # mostra endereço, porta, usuário e senha para o app
./anicli library --ip tailscale0                                # endereço do Tailscale (IP ou interface)
./anicli config set library_enabled true                        # liga junto com a TUI

# Calcular tamanho total de vídeos/pastas/listas na nuvem (sem baixar arquivos)
./anicli size "Animes/Letra R/Re-Zero"
./anicli size --list fila

# Integração MyAnimeList (OAuth2 PKCE — crie um Client ID grátis em myanimelist.net/apiconfig)
./anicli mal login
./anicli mal status
./anicli mal list --status plan_to_watch --available-only
./anicli mal list --refresh            # atualiza catálogo Jikan e índice de pastas da nuvem
./anicli mal export minha-ptw --status plan_to_watch
./anicli mal stream --status plan_to_watch --per-entry   # rode de novo depois: só o que falta é enviado
./anicli mal update "Re:Zero" --status watching --episodes 12 --score 9

# Download local (preserva pasta base + cover.jpg; --ost inclui OST; --reencode converte com FFmpeg)
./anicli download "Animes/Letra R/Re-Zero"
./anicli download --ost --reencode "Animes/Letra R/Re-Zero"
./anicli download --what-fits "Animes/Letra R/Re-Zero"   # se não couber tudo, traz os arquivos que couberem

# Stream criptografado zero-disco para Google Drive (.tar.enc com Nome_do_Anime por padrão)
ANICLI_PASSWORD="sua-senha" ./anicli stream "Animes/Letra R/Re-Zero"
./anicli stream --container MeuBackup "Animes/Letra R/Re-Zero"
./anicli stream "Animes/Letra R/Re-Zero" --if-exists replace   # padrão: add, envia só o que falta no contêiner

# Upload de pastas/arquivos locais para .tar.enc e combinação mista com layout personalizado (=>, --mkdir, --rename, --wrap)
./anicli upload ./AnimeLocal
./anicli stream "Animes/Letra N/[Anitsu] No Game No Life" "remote:gdrive:Animes/Letra N/NGNL_Extras.tar.enc|Extras => [Anitsu] No Game No Life/Extras"
./anicli stream "Animes/Letra N/No Game No Life" --rename "No Game No Life=NGNL" --mkdir "NGNL/Notas" --wrap "Colecao_NGNL"

# Juntar vídeo, dublagem e legendas de fontes diferentes, sem re-encodar (requer FFmpeg)
./anicli mux download --video nyaa:1234567 --audio "Animes/Letra F/Frieren" --audio-lang por --subs tosho:686871 --subs-lang por -o ~/Videos
./anicli mux stream   --video nyaa:1234567 --audio "Animes/Letra F/Frieren" --audio-lang por -r gdrive:Animes
./anicli mux download --video ~/Videos/Frieren --subs ~/Legendas/Frieren --subs-delay -500 --keep-subs   # legendas soltas, 0,5 s mais cedo
./anicli mux download --video nyaa:1234567 --audio ~/Dub/PT --audio ~/Dub/EN --subs nyaa:7654321 --subs-track 1,3   # duas dublagens e duas legendas da mesma fonte
./anicli mux download --preset dual --video nyaa:1234567 --subs nyaa:7654321       # áudio jpn do vídeo + por da outra fonte, legendas das duas
./anicli mux download --video nyaa:1234567 --audio "remote:gdrive:Letra F/Frieren.tar.enc" --dry-run     # só confere os pares e as faixas

# Nyaa: buscar, espiar, baixar ou fazer stream direto para .tar.enc
./anicli nyaa search "frieren"
./anicli nyaa peek 1234567
./anicli nyaa download -i "Extras/" 1234567
./anicli nyaa stream --stage-first 1234567

# AnimeTosho: buscar (aid:<n> = anime AniDB), espiar, baixar ou fazer stream
./anicli tosho search "frieren" --sort seeders
./anicli tosho search "aid:17617" --sort size-d --json
./anicli tosho peek 686871                                     # ou o link https://animetosho.net/view/686871
./anicli tosho download -i "Extras/" 686871
./anicli tosho stream tosho:686871 tosho:683481
./anicli download "tosho:686871|Season 1"                       # alvos tosho: funcionam em download/stream/play/size/listas

# Sincronizar listas, configurações e sessões (criptografado via rclone); o primeiro liga o automático
./anicli sync status
./anicli sync merge --conflict merge

# Pôr mais espaço no backup com outro remoto do rclone (outra conta, outro serviço)
./anicli remotes                                  # lista com o espaço livre de cada um
./anicli remotes add gdrive2:Animes
./anicli remotes default gdrive2:Animes           # os animes novos passam a ir para este
./anicli remotes rm gdrive2:Animes                # sai do backup; os arquivos continuam lá

# Mover um anime (com todas as partes) ou uma pasta para outro remoto do backup
./anicli remote move Frieren.tar.enc --to gdrive2
./anicli remote move "Letra S" --to gdrive2:Animes --no-trash   # apaga os originais de vez, depois de conferir a cópia

# Juntar em um arquivo só um contêiner que está em partes (precisa da senha)
./anicli remote join Frieren.tar.enc
./anicli remote join Frieren.tar.enc --to gdrive2 --no-trash    # deixa o arquivo novo em outro remoto e apaga os antigos de vez

# Listar, espiar (peek), baixar capas/OST e restaurar arquivos .tar.enc do remoto
./anicli remote ls
./anicli remote peek Re-Zero.tar.enc
./anicli remote restore Re-Zero.tar.enc --only "Re-Zero/Season 2" --ost --out ./restaurado
./anicli remote restore Re-Zero.tar.enc --out ./restaurado
./anicli remote extras Re-Zero.tar.enc "gdrive:Animes/Letra N/No Game No Life"
./anicli remote ost Re-Zero.tar.enc

# Criar e usar listas de download
./anicli list create fila "Animes/Letra R/Re-Zero" "Animes/0-9/86 Eighty-Six"
./anicli download --list fila
./anicli stream --list fila             # 1 contêiner combinado
./anicli stream --list fila --per-entry # 1 contêiner por item da lista

# Baixar apenas capas (Anitsu, World Cloud, Nyaa, Local ou Remoto .tar.enc / rclone)
./anicli covers --list fila
./anicli covers "remote:gdrive:Animes/Letra N/No_Game_No_Life.tar.enc" "gdrive:Animes/Letra T/Tenki no Ko"
./anicli covers "local:$HOME/Downloads/Re-Zero"   # também dá capa aos álbuns da OST que estão lá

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
| `1`–`9` / `Tab` | Alternar entre abas (`Acervo`, `Buscar`, `Catálogo`, `MAL`, `Listas`, `Remoto`, `Local`, `Transf.`, `Config.`) |
| `↑↓` / `j k` / `PgUp PgDn` | Mover cursor / rolar listas e modais |
| `Enter` / `→` / `Bksp` / `←` | Entrar na pasta (ou abrir no Acervo / Peek no Nyaa) / voltar restaurando cursor na pasta anterior |
| `Espaço` / `a` / `c` / `e` | Marcar item (Anitsu/Remoto/Local) / marcar todos / limpar seleção / Gerenciador de Seleção |
| `o` / `O` | Abrir local exato da pasta/arquivo no Acervo (ou filtrar/localizar na aba `MAL`) |
| `/` ou `Ctrl+F` / `f` | Busca global (catálogo + nuvem) / filtrar lista ou pasta atual (`f`). Em `Catálogo`, `/` filtra pelo nome, e `f` por gênero, estúdio, ano, nota… (veja [abaixo](#escolher-no-catálogo)) |
| `N` / `t` *(Buscar)* | Buscar torrents no Nyaa (`p`/`Enter` espia arquivos; `+`/`s` no Peek adiciona/envia) |
| `A` / `Ctrl+S` *(Buscar)* | Buscar no AnimeTosho (`Ctrl+S` alterna Anitsu → Nyaa → AnimeTosho; `t` volta ao Anitsu e reabre o último site de torrents); na lista: `K` ordena, `a` lista todas as releases do anime (AniDB), `]`/`[` paginam, `r` refaz sem cache |
| `U` / `7` | Abrir aba `Local` para navegar e selecionar arquivos/pastas locais |
| `i` / `I` / `z` | Inspecionar vídeo + nota (Anitsu, Remoto, Peek e Seleção) / tudo do item em foco, com a sinopse do anime (`I`) / tamanho (`z`) |
| `V` | Ver ampliada a capa do anime ou do álbum em foco, também ao espiar um contêiner (`↑↓`/roda do mouse: anterior/próximo; `Esc` ou `V` fecha) |
| `L` / `Tab` *(Seleção)* · `Ctrl+L` *(D/S)* | Editor em árvore de layout (`n` nova pasta, `r` renomear, `m` mover, `u` subir nível, `W` agrupar, `R` restaurar) |
| `n` / `R` *(Local/Remoto)* | Criar nova pasta / renomear arquivo ou pasta no disco local ou remoto rclone |
| `u` *(Local/Remoto)* | Atualizar a listagem. Ela também se atualiza sozinha quando uma transferência termina; `Local`, ainda, sempre que você volta à aba |
| `x` *(Local/Remoto)* | Apagar os marcados, ou o que está em foco: mostra antes o que se perde e pergunta (veja [abaixo](#apagar)) |
| `m` *(Remoto)* | Mover os marcados, ou o que está em foco, para outro remoto do backup (veja [abaixo](#mover-para-outro-remoto)) |
| `J` *(Remoto)* | Juntar em um arquivo só cada contêiner que está em partes: os marcados, ou o que está em foco (veja [abaixo](#juntar-em-um-arquivo-só)) |
| `C` *(Remoto)* | Copiar os marcados, ou o que está em foco, para a segunda cópia do backup, ou só conferir se estão inteiros (veja [abaixo](#segunda-cópia-do-backup)) |
| `m` | Editar entrada no MAL ou mover/renomear destino (`=>`) na Seleção (`Tab`/`↑↓` sugere) |
| `a`/`p`/`C`/`h`/`x`/`t` *(MAL)* | Filtrar lista MAL (Assistindo, Planejado, Completo, Em pausa, Dropado, Todos) · `S` ordena · `E` exporta |
| `d` / `s` / `S` / `v` / `w` | Baixar (abre opções de capa/OST/FFmpeg) / Stream `.tar.enc` (`S` opções) / baixar só as capas, as dos [álbuns da OST](#capa-de-cada-álbum) também / salvar lista |
| `Y` / `y` *(Listas/Login)* | Sync criptografado do aplicativo (listas, configurações, sessões, o que você assistiu e os lançamentos esperados, via rclone) |
| `W` *(Login)* / `Enter` | Entrar no World Cloud (público, sem login) / Entrar com Discord OAuth |
| `o` *(Remoto)* | Remotos do backup: ver o espaço livre, adicionar, tirar, escolher o padrão e abrir a [lixeira](#lixeira) (`e`), para restaurar ou esvaziar |
| `p` / `i` / `r` / `v` / `O` / `g` *(Remoto)* | Espiar `.tar.enc` / inspecionar / restaurar (c/ capas & OST) / baixar capa / baixar capa+OST / trocar pasta |
| `P` | **Assistir** no player externo: no episódio em foco toca dele em diante (com os próximos da pasta); também pastas, seleção, listas, Catálogo, MAL, Nyaa, Remoto e Peek (`.tar.enc`/torrent). Na janela ▶: `Enter` toca daqui, `o` só este, `y`/`Y` copia URL/playlist, `I` todas as URLs, `x` para, `Esc` deixa em segundo plano |
| `p` / `x` / `u` / `c` / `Enter` *(Transf.)* | Pausar-retomar / cancelar (ou parar a reprodução ▶) / priorizar fila / limpar concluídas / reabrir a janela ▶ |
| `r` *(Transf.)* | Tentar de novo uma transferência que falhou, ou retomar uma que ficou da última vez (veja [abaixo](#fila-que-sobrevive-ao-fechar)) |
| `B` | **Biblioteca** no celular/TV (SMB ou WebDAV): `Enter` liga/desliga, `y` copia a URL, `i` troca o IP, `n` troca a senha, `a` liga junto com o aniCLI (veja [abaixo](#biblioteca-no-celular-e-na-tv)) |
| `b` | Marcar como visto o episódio em foco, ou os marcados com `Espaço`; de novo, desmarca. Vale em `Acervo`, `Buscar`, `Remoto` e `Local`, dentro de um contêiner ou torrent e na janela ▶ (veja [abaixo](#continuar-assistindo)) |
| `W` | **Continuar assistindo**: o que você está vendo, aqui ou no celular. `Enter` toca o próximo episódio (ou continua o que parou), `b` marca o próximo como visto, `u` volta um, `m` atualiza o MAL com o que você terminou, `n` deixa o MAL como está, `x` tira o anime da lista (veja [abaixo](#continuar-assistindo)) |
| `L` | **Lançamentos esperados**: o que você espera sair em BD. `a` adiciona (as temporadas e os filmes do anime em foco, ou qualquer um pelo nome), `Enter` mostra o que saiu, `e` muda o que serve, `t` marca como seu, `x` tira da lista, `r` procura agora, `s` mostra as sugestões (veja [abaixo](#lançamentos-esperados)) |
| `H` | **Estatísticas**: `←→` troca de página (resumo, lista, gostos, vistos, backup, transferências), `↑↓` rola (veja [abaixo](#estatísticas)) |
| `M` | **Juntar faixas** (`mux`): vídeo de um item, áudio e legendas de outros. `M` abre a janela com o item em foco (ou os marcados, inclusive no Peek) em mãos e `Enter` dá um papel a ele; as fontes ficam guardadas enquanto você busca a próxima em outra aba, e a predefinição (`←→` na primeira linha) escolhe as faixas (veja [abaixo](#juntar-faixas-de-arquivos-diferentes-mux)) |
| `F` | **Comparar fontes**: vídeo, áudio, legendas, tamanho e nota dos itens marcados, ou do item em foco com o que há no Nyaa e no AnimeTosho; `Enter` leva a escolha ao `mux` (veja [abaixo](#comparar-fontes)) |
| `D` | **Backup**: o que falta da sua lista do MAL, o que está incompleto, o que está repetido e o que não tem segunda cópia. `←→` muda a seção, `Tab` o status do MAL, `Espaço` marca, `s` envia só o que falta, `d` baixa, `F` compara, `f` procura no Nyaa, `x` apaga um repetido, `r` lê de novo (veja [abaixo](#situação-do-backup)) |
| `Ctrl+P` / `:` | Paleta de comandos: busca difusa (sem acentos) por qualquer ação da aba atual, global ou troca de aba |
| `?` / `Esc` / `q` | Ajuda completa (gerada dos atalhos, aba atual primeiro) / limpar filtro ou fechar modal / sair (pede confirmação se houver transferência ativa) |

Ações destrutivas — sair com transferência ativa, sair da conta, excluir lista e cancelar transferência em andamento — abrem um diálogo de confirmação (`S` confirma, `N`/`Esc` volta; o botão seguro vem focado). Em telas a partir de 72 colunas, um painel **Detalhes** à direita mostra o item em foco (capa, tamanho, caminho, progresso, notas) e as ações da aba. Mouse/toque: toque numa aba, linha, pílula do MAL, dica do rodapé, no contador de seleção ou na capa (abre ampliada); toque duplo abre/ativa.

## Escolher no catálogo

O catálogo do Anitsu já vem com o que o MyAnimeList diz de cada anime: gêneros, estúdio, tipo, ano, nota e sinopse.

- **Escolher**: `f` em `3 Catálogo` abre a janela de filtros. Entre em *Gênero* ou *Estúdio* e digite para achar o que procura; os gêneros incluem temas (Escola, Isekai, Viagem no tempo) e públicos (Shounen, Josei). Marcar vários gêneros pede todos eles; vários estúdios, tipos ou anos, qualquer um. O número ao lado de cada opção diz quantos animes sobram com ela. Dá para combinar com `/` (nome) e com as letras, e mudar a ordem para nota, ano ou popularidade. `Esc` na lista limpa o filtro.
- **Do que trata**: `I`, em qualquer aba, mostra a sinopse do anime em foco, mesmo que o item seja um episódio, um contêiner do backup ou um torrent. Ela está em inglês, como no MyAnimeList. Em telas largas, o começo dela aparece no painel **Detalhes**.
- **No terminal**: `anicli catalog --genre … --studio … --type … --year … --score … --sort …`, com `--synopsis` para ler as sinopses, e `anicli catalog info <anime>` para um só.
- **O que falta**: cerca de 3% dos animes vieram sem gênero, e um filtro por gênero não os mostra. O World Cloud não informa nada disso: o aniCLI usa os dados do mesmo anime no catálogo do Anitsu, e os que não existem lá (perto de um quarto) ficam sem.

## Reprodução em players externos

- **Como funciona**: `P` (TUI) ou `anicli play` resolve os alvos, sobe um servidor em `127.0.0.1` (porta aleatória ou `player_port`) com um token aleatório em todas as URLs e abre o player. Pastas e seleções viram uma playlist M3U em ordem natural; sem vídeos, toca o áudio (OST). O player pode avançar, voltar e pular à vontade: cada busca vira um pedido HTTP Range respondido direto da fonte.
- **Troca de legenda/áudio sem travar**: players baseados no mpv (mpv, mpv-android, mpvEx, mpvRex, IINA) descartam o que tinham em buffer a cada troca de faixa e releem desde um segundo antes do ponto atual, até 150 MiB atrás do que já leram. A sessão guarda em RAM os últimos ~192 MiB servidos de cada fonte remota (Anitsu, World Cloud, `rclone`, `.tar.enc`), então essa releitura sai da memória na hora, e o que falta segue da fonte. Os pedidos à Anitsu/World Cloud usam HTTP/2: a conexão sobrevive ao player desligar e religar, e cada busca começa em ~0,3 s em vez de 1–2 s. Nada disso vai para o disco; a memória é liberada ao parar.
- **Com transferências em andamento**: enquanto o player espera dados (ao começar, ao pular ou quando a rede não dá conta dos dois), downloads, envios, torrents e o que mais estiver na aba `8 Transf.` vão devagar, e cada um diz `Devagar: o player espera dados`. Quando o player tem o bastante, eles voltam a usar a rede toda. Se a espera não é por causa deles (um servidor lento, um torrent com poucos seeds), o aniCLI percebe e os deixa seguir. Vale para o que toca no mesmo aniCLI: a tecla `P` e a biblioteca de rede. Para desligar: `9 Config.` › *Player primeiro* (`player_first`).
- <a id="capa-dentro-das-músicas"></a>**Capa dentro das músicas**: pela rede, o player recebe uma música de cada vez e não vê o `cover.jpg` que está na pasta dela. Por isso o aniCLI põe a capa do álbum dentro das músicas (MP3 e FLAC) que não têm imagem, enquanto as envia: com `P`, com `anicli play` e pela [biblioteca](#biblioteca-no-celular-e-na-tv). Os arquivos, no dispositivo e nas nuvens, continuam como são.
  - A capa é a imagem que está na pasta da música, ou perto (`Scans/Front.jpg`, a pasta do álbum ao lado de `CD1`). Sem nenhuma, é a do álbum na loja da Apple ou, na falta dela, a da temporada ou do anime, com as mesmas regras de [Capa de cada álbum](#capa-de-cada-álbum).
  - Só a primeira música de um álbum espera pela capa, por até 3 s. Se a do álbum demora mais, ela toca com a do anime, e as seguintes já vêm com a certa.
  - Para a primeira quase nunca esperar, a procura começa antes de ela tocar:
    - Pela biblioteca, assim que o app abre a pasta do álbum. Num torrent, só depois que algo dele tocou, porque abrir uma pasta não o faz baixar.
    - Com `P` e `anicli play`, assim que o servidor está pronto, para o álbum em que o player vai começar (na janela ▶, o que está sob o cursor). Enquanto um álbum toca, é a vez do próximo da fila.
    - Só vale para o último álbum: se você passar a outro sem tocar nada, a procura do anterior para.
  - Para o player, cada MP3 ou FLAC tem 240 KB a mais, com ou sem capa: é o lugar dela.
  - Para desligar: `9 Config.` › *Capa dentro das músicas* (`song_covers`).
- **Fontes**: Anitsu/World Cloud (Range com cookie/sessão no processo), local (`sendfile`), `rclone` (um processo só, que serve todas as pastas), `.tar.enc` (decifra só os blocos pedidos; exige a senha via `ANICLI_PASSWORD`, `default_password` ou `--ask-password`) e Nyaa (prioriza as peças que o player lê, baixa o resto do episódio em segundo plano enquanto ele toca e apaga o cache ao parar).
- **Pular num torrent**: o que os peers ainda iam mandar do ponto antigo é cancelado, e o que vem depois do ponto novo chega primeiro. O resto do episódio volta a baixar uns dois segundos depois. Um torrent é feito de peças de até 16 MiB, e o player não espera pelo começo da peça em que caiu, nem ao pular, nem ao abrir um episódio que começa no meio de uma (comum em pacotes de temporada).
- **Players**: `player_cmd` vazio/`auto` procura `mpv`, `vlc`, `celluloid`, `haruna`, `smplayer`… (macOS: `mpv`, `iina`, `vlc`; Windows: `mpv`, `vlc`). No Termux usa um intent `VIEW` que entrega a **playlist** ao app escolhido (VLC, mpv-android, mpvEx etc.) anunciada com o tipo do vídeo, para o Android oferecer os mesmos players de um episódio (e não apps de música). Se o app não abrir playlists (busca a playlist e não pede nenhum episódio em 10 s), o aniCLI abre só o episódio e segue assim na sessão; `Enter` na janela ▶ abre outro. `none` só mostra/copia as URLs; um comando próprio recebe `{url}` (playlist quando há vários itens), `{mime}` e `{title}`.
- **TV/celular na rede**: `--lan` ou `player_bind lan` (alterna com `Enter` em `9 Config.`) abre o servidor na rede local e mostra as URLs com o IP do dispositivo, mais uma página simples (`/<token>/`) para navegadores de TV. Fora desse modo, só o próprio dispositivo acessa.
- **Qual IP vai no link**: por padrão, o da rota padrão. Quando a TV/celular chega por outra rede (Tailscale, Wi-Fi com VPN ligada, ponte do WSL ou Docker), `i` na janela ▶ alterna entre os IPs deste dispositivo e `y`/`Y` passam a copiar a URL/playlist com o escolhido; `I` lista todos. A escolha fica salva (`player_share_ip`, também em `9 Config.` › IP do link) e vale para as próximas sessões; se o IP mudar (DHCP), segue a mesma interface. No CLI: `--ip <IP|interface>`. Não é sincronizada entre dispositivos.
- **Termux**: para sessões longas com o app de vídeo em primeiro plano, rode `termux-wake-lock` antes, para o Android não suspender o Termux.

## Biblioteca no celular e na TV

`P` manda um vídeo para o player; a biblioteca faz o contrário: o app do celular ou da TV escolhe. Ligue com `B` na TUI (ou `anicli library`) e adicione uma conexão no app uma vez só: o endereço, a porta e a senha não mudam.

No mpvRex: **Rede** › **Adicionar conexão**, protocolo **SMB**, e copie os campos da janela:

| Campo | Valor |
| --- | --- |
| Endereço host/IP | o IP mostrado (`i` troca, ex.: para o do Tailscale) |
| Porta | `8730` (no lugar da `445` que o app sugere) |
| Caminho | `anicli` |
| Nome de usuário | `anicli` |
| Senha | a mostrada na janela |

Deixe **Acesso anônimo** desmarcado.

- **SMB ou WebDAV**: os dois funcionam na mesma porta, com o mesmo caminho, usuário e senha. No mpvRex, use **SMB**: é só nele que o app põe os outros episódios da pasta na fila, com próximo, anterior e o seguinte começando sozinho (no WebDAV ele toca um arquivo e volta para a lista). O WebDAV serve para os apps sem SMB, ou que não deixam mudar a porta dele.
- **O que aparece**: `Anitsu` (com login), `World Cloud`, `Backup` (o `default_remote` e os outros [remotos do backup](#backup-em-vários-remotos), juntos), `Listas` e `Baixados`. Um `.tar.enc` aparece como uma pasta, com todas as [partes](#contêineres-em-partes) juntas, e só os trechos pedidos são baixados e decifrados.
- **Músicas**: as da OST chegam com a [capa do álbum dentro](#capa-dentro-das-músicas), mesmo as que não têm imagem.
- **Torrents das listas**: são pastas como as outras, também em `Continuar assistindo`. Abrir a lista só lê o que há em cada um. O torrent começa a baixar quando o app abre um arquivo, e o episódio só vem inteiro depois que começa a tocar: as miniaturas que alguns apps fazem custam poucos MB.
  - Começar demora mais que na nuvem, porque antes é preciso achar quem tenha o arquivo. Se o app desistir, abra de novo.
  - O que foi baixado fica na pasta temporária (`temp_dir`), com as regras de [quando não cabe no disco](#quando-não-cabe-no-disco), e é apagado 5 min depois que ninguém mais o lê. Até 3 torrents ficam abertos: o próximo, ou a falta de espaço, fecha o que está parado há mais tempo.
  - Um torrent que demora a dizer o que tem fica fora da lista; abra a pasta de novo para ver se ele chegou. Se ele saiu do ar, a janela da biblioteca diz.
- **Duas senhas**: a que o app pede (`library_password`) é criada na primeira vez, só com letras e números fáceis de digitar. A dos contêineres continua sendo a de sempre (`default_password`, `ANICLI_PASSWORD` ou `--ask-password`), fica no aniCLI e nunca vai para o app.
- **Segurança**: só leitura (nada pode ser apagado ou enviado por ela), sempre com senha. A conexão não é criptografada, então use em redes suas: Wi-Fi de casa ou Tailscale.
- **Nomes**: `#`, `?`, `%`, `+` e `\` aparecem como `＃`, `？`, `％`, `＋` e `＼`, porque alguns apps não conseguem abrir endereços com eles. Os arquivos não são renomeados.
- **Pastas atualizadas**: a nuvem é relida a cada 10 min, o backup a cada 1 min, e listas e baixados na hora. Se uma pasta não abrir, a janela da biblioteca mostra o motivo; se ela demorar demais e o app desistir, abra de novo: a leitura continua em segundo plano. A primeira abertura do `World Cloud` leva uns 10 s.
- **Ficar ligada**: a da TUI desliga quando ela fecha. Para mantê-la ligada, deixe `anicli library` rodando (`tmux`, serviço…). Só uma por porta; `library_port` muda a porta. Nada disso é sincronizado entre dispositivos.

## Continuar assistindo

O aniCLI anota o que você assiste: com `P` na TUI, com `anicli play` e pela [biblioteca](#biblioteca-no-celular-e-na-tv) no celular ou na TV.

- **Onde aparece**: `W` em qualquer aba abre a janela, com o mais recente primeiro. Na biblioteca, a pasta **Continuar assistindo** tem uma pasta por anime. Ela começa no próximo episódio, ou no que você parou, com as legendas dele, e segue com os outros da pasta. No terminal, `anicli continuar` mostra a lista, e `anicli continuar play 2` toca o segundo item de onde parou.
- **Como sabe até onde foi**: pelo que o player lê do arquivo. A duração vem do próprio vídeo (MKV e MP4) ou, se não der, do ritmo da leitura. Um episódio conta como assistido quando você passa de 85% dele e viu pelo menos metade. Também conta quando o player segue para o próximo da pasta depois de 60%. Pular para o fim não conta, nem os primeiros 45 s (é o que os apps leem para fazer miniaturas). A posição mostrada é uma estimativa: os players leem um pouco adiante. Pelo SMB, o app fecha o arquivo quando você para, então o aniCLI sabe onde foi. Pelo WebDAV e pelos links do `P`, depois que o player leu o arquivo até o fim ele não avisa mais nada: o aniCLI conta que ele tocou até o fim, a não ser que o próximo episódio da pasta abra antes.
- **Marcar à mão**: viu um episódio em outro lugar? Nas listas, `b` marca como visto o que está em foco, ou os marcados com `Espaço`, e `b` de novo desmarca. Vale também para os arquivos de um contêiner ou torrent (`Enter` nele) e na janela ▶. Os vistos ficam com ✓ no lugar do ícone, inclusive os que você assistiu até o fim. O ✓ é do arquivo: aparece no mesmo arquivo do Acervo, do backup e do disco, mas não em outra release do episódio. Na janela `W`, `b` marca o próximo episódio sem abrir a pasta, e `u` volta um, para quando você dormiu e o aniCLI contou como visto. O que você marca também pode ir para o MAL. Desmarcar não diminui a contagem lá.
- **MyAnimeList**: com a TUI aberta, um aviso diz quando um episódio termina, e `W` › `m` atualiza a entrada. O que você assistiu com a TUI fechada (pelo celular, com `anicli library`) espera na janela, e `m` confirma tudo de uma vez. No terminal: `anicli continuar mal` pergunta anime por anime (`--yes` atualiza sem perguntar). Só aumenta a contagem, nunca diminui, e não mexe em entradas completas. Com várias temporadas numa pasta, o episódio vai para a temporada certa pelo número dela (`S2`, `2nd Season`) ou pela numeração corrida. Quando não dá para saber de que entrada um episódio é, ele fica de fora.
- **Em mais de um dispositivo**: o sync ([automático](#sync-automático), ou com `Y` em `5 Listas` e `anicli sync`) leva o que você assistiu de um para o outro, e você continua em um o que começou no outro. Nada é sobrescrito, nem com `--force`: o de cada dispositivo é somado ao dos outros, e de cada episódio vale o que aconteceu por último (assistir mais um pouco, marcar, desmarcar). O que um já disse ao MAL os outros não perguntam de novo. *Push* só envia, *Pull* só traz. O que foi assistido de uma pasta no disco de outro dispositivo continua daqui pela mesma pasta nos seus downloads ou, sem ela, pelo Anitsu; quando não está em nenhum dos dois, a janela diz "não está aqui". Para deixar de fora: desmarque *O que você assistiu* na janela do sync, ou `--no-watched`. Atualize o aniCLI em todos: uma versão anterior a esta não lê nem envia o que você assistiu.
- **Onde fica**: em `watch.json`, na pasta de dados do aniCLI.

## Lançamentos esperados

O BD de uma temporada, ou de um filme, pode levar meses para sair. `L` em qualquer aba abre a lista do que você espera, e o aniCLI procura por você.

- **Pôr na lista**: `L` e `a` mostram as temporadas e os filmes do anime em foco, a começar pelo mais novo que já estreou, e `Enter` escolhe um. Para outro anime, digite o nome. Dá para esperar também o que ainda não estreou. No terminal: `anicli releases add classroom of the elite 4`, ou `mal:59708`.
- **Sugestões**: `s` na janela compara o backup com a sua lista do MAL e sugere o que ele só tem em WEB, TV ou DVD, e o que acabou nos últimos 2 anos e não está nele. As maiores notas vêm primeiro, e o que você largou fica de fora. `Espaço` marca, `a` marca todas, `Enter` espera o BD das marcadas (ou da que está em foco) e `x` não sugere mais, em nenhum dispositivo (se mudar de ideia, ponha-o na lista pelo nome). No terminal: `anicli releases suggest`, com `add 1 3-5` ou `rm 2`. De que foi feito um episódio é o que o nome dele ou o da pasta diz: se não diz, ele não é sugerido. O backup é como foi lido da última vez, em `D`.
- **O que conta como lançado**: um BD com todos os episódios, com legendas em inglês ou português. O resto aparece em *Não serve*, com o motivo: só o volume 1, disco (BDMV), sem legendas, em outro idioma. Gravações de cinema nunca aparecem, nem os episódios semanais.
- **Temporadas em partes** (*Dr. Stone: Science Future*, *Part 2* e *Part 3*): cada parte é um item, como no MyAnimeList. Quem espera a terceira não é avisado de um BD que só tem as primeiras; um que tem a temporada inteira conta para todas.
- **Mudar o que serve** (`e`, ou `anicli releases set`): *WEB* aceita também uma versão completa que não veio de BD. A segunda opção aceita discos, e também o que está sem legendas ou em outro idioma. E *Só se tiver* pede palavras no título: `dual 1080p -remux` quer dois áudios em 1080p e nada de remux.
- **Quando procura**: ao abrir o aniCLI e a cada 6 horas com ele aberto; do que ainda não estreou, uma vez por dia. `r` procura na hora. Quando algo sai, um aviso e um som contam, e o topo da tela mostra **saiu** até você abrir a janela. Para procurar só com `r`: *Procurar lançamentos* em `9 Config.`, ou `anicli config set release_checks false`. Cada aparelho tem o seu ajuste.
- **Com o aniCLI fechado**: `anicli releases check` procura uma vez, e só escreve se houver novidade. Serve para o `cron`, ou para o agendador do Termux (`termux-job-scheduler`), onde o aviso vem como [notificação](#som-ao-terminar).
- **O que saiu**: `Enter` lista os lançamentos, o melhor primeiro (os que o SeaDex recomenda, e depois os com mais seeders). Dali, `Enter` mostra os arquivos, `d` baixa, `s` envia, `P` assiste, `F` compara e `w` salva em uma lista. Baixar, enviar ou juntar (`mux`) o lançamento inteiro marca o anime como seu, e ele não é mais procurado. `t` faz isso à mão, e desfaz.
- **Como reconhece**: pelo título, e no AnimeTosho também pelo número do anime no AniDB. O aniCLI descobre esse número em duas tabelas públicas (`arm.haglund.dev` e `api.ani.zip`), e as temporadas no AniList. Só vão o nome ou o número do anime, sem login.
- **Em mais de um dispositivo**: o [sync](#sync-automático) leva a lista de um para o outro, e o que você já viu em um não é novidade no outro. Para deixar de fora: desmarque *Lançamentos esperados* na janela do sync, ou `--no-releases`. Atualize o aniCLI em todos: uma versão anterior a esta não lê nem envia a lista.
- **Onde fica**: em `releases.json`, na pasta de dados do aniCLI.

## Estatísticas

`H` em qualquer aba, ou `anicli stats`, mostra em números o que você vê, guarda e transfere. São seis páginas:

- **Resumo**: um pouco de cada uma.
- **Lista**: a sua lista do MyAnimeList. Quantos animes em cada situação, as suas notas ao lado da média de todo mundo, tipos, épocas, o que tomou mais tempo e quantas horas ainda faltam do que você vê ou planeja ver.
- **Gostos**: os gêneros e estúdios que você mais vê, os das suas maiores notas, e do que você gostou mais, ou menos, do que os outros.
- **Vistos**: o que você viu com o aniCLI. Um calendário com as horas de cada dia, os dias seguidos, os animes que levaram mais horas.
- **Backup**: quanto do que você completou está nele, os maiores animes, a qualidade, o codec, quem lançou e quando chegou.
- **Transferências**: o que foi baixado e enviado, a que velocidade, o que foi movido e conferido, e quanto espaço os re-encodes economizaram.

O que conta, e como:

- **Desde quando**: as transferências contam a partir desta versão do aniCLI; as de antes não aparecem. O que você viu antes aparece pelo que o [*Continuar assistindo*](#continuar-assistindo) sabe, no último dia em que você viu cada episódio.
- **Baixado e enviado**: baixado é o que veio para ficar. O que só passa pelo dispositivo a caminho do backup conta apenas como enviado. Não conta o que já estava no disco, nem o que você assiste direto da internet. O que se perdeu e foi de novo conta outra vez.
- **A mais rápida** é a maior velocidade média de uma transferência inteira, de pelo menos 100 MiB.
- **Vistos**: um episódio conta quando é visto até o fim, e as horas são as que tocaram. O que você só marcou como visto (`b`) conta como episódio, mas sem horas nem dia.
- **Backup**: vale como foi lido da última vez; `D` ou `anicli backup` leem de novo. Qualidade, codec e grupo são os que os nomes dos arquivos e das pastas dizem.
- **Em mais de um dispositivo**: o [sync](#sync-automático) soma os números de todos. Como mudam o tempo todo, eles não provocam um sync: vão junto com o próximo. Para deixar de fora: desmarque *Estatísticas* na janela do sync, ou `--no-stats`. Atualize o aniCLI em todos: uma versão anterior a esta não conta nada.
- **Onde fica**: em `stats.json`, na pasta de dados do aniCLI. São só números, por dia e por dispositivo: o que foi baixado ou assistido não está ali.

## Fila que sobrevive ao fechar

Cada download, stream, restauração, mudança de remoto e envio de capas/OST fica guardado até terminar. As junções do `mux` são a exceção: essas param ao fechar.

- **Ao abrir de novo**: se ficou alguma transferência pela metade, o aniCLI pergunta se quer retomá-las. **Retomar** põe todas na fila, na mesma ordem. **Depois** deixa elas na aba `8 Transf.`, onde `r` retoma uma e `x` descarta. Nada começa a usar a rede sem você pedir.
- **De onde para**: o que já foi feito é pulado. Os arquivos baixados inteiros ficam, os pela metade continuam do ponto em que pararam, e um stream manda só o que o contêiner ainda não tem (veja [contêineres em partes](#contêineres-em-partes)).
- **Tentar de novo**: o que falha pela rede ou pelo remoto (conexão caída, tempo esgotado, Drive ou `rclone` com erro passageiro) é tentado de novo sozinho, depois de 1, 5 e 15 min. Senha errada, arquivo que não existe e disco ou Drive cheio não são (veja [o que fazer](#quando-não-cabe-no-disco)). A aba `8 Transf.` mostra quando vem a próxima tentativa, e `r` tenta na hora. O que falhou fica na lista, e na fila depois de fechar, até você tentar de novo (`r`), descartar (`x`) ou limpar (`c`).
- **Senhas**: nunca são guardadas. Ao retomar, vale a de sempre (`ANICLI_PASSWORD` ou `default_password`). Se a transferência foi enviada com uma senha digitada na hora, o aniCLI pede ela de novo.
- **Sem a TUI**: `anicli fila` lista o que ficou, e `anicli fila run` roda tudo num terminal comum (tmux, Termux, um servidor), com as mesmas novas tentativas. `anicli fila rm 2` tira uma, e `rm all` tira todas. Cada transferência só roda em um aniCLI por vez: as de uma TUI aberta ficam com ela.
- **Onde fica**: em `queue.json`, na pasta de dados do aniCLI. Não é sincronizado entre dispositivos.

## Sync automático

Depois do primeiro sync feito à mão num aparelho (`Y` em `5 Listas`, ou `anicli sync`), os seguintes acontecem sozinhos, e suas listas, configurações, [o que você assistiu](#continuar-assistindo) e os [lançamentos que você espera](#lançamentos-esperados) ficam iguais em todos.

- **Quando**: ao abrir o aniCLI, um ou dois minutos depois da última mudança, quando você volta depois de uns 10 min sem mexer nele, e ao fechar, se algo mudou. Fechar espera o sync, que leva alguns segundos: `Enter` (*Fechar já*) não espera, e o que falta vai da próxima vez. `anicli play`, `continuar`, `library`, `releases` e `stats` também sincronizam.
- **O que vai**: o mesmo do último sync feito à mão, então o que você desmarcou nele continua de fora. As sessões (Anitsu/MAL) só vão com o `Y`: elas se renovam com um código que vale uma vez, e aparelhos que as trocassem sozinhos acabariam todos desconectados.
- **Como junta**: como no *Merge*. O que muda em um aparelho muda nos outros, o que inclui apagar uma lista. Se dois mudaram a mesma lista, ela fica com os itens de ambos; se mudaram a mesma configuração, vale a de quem mexeu por último.
- **Senha**: a padrão (`ANICLI_PASSWORD` ou `anicli config set-password`). Sem ela o automático não acontece, porque não há a quem perguntar.
- **Começar de novo em um aparelho**: depois de `anicli config reset --all`, ou de apagar as configurações dele, o automático só volta com um sync feito à mão. Assim os valores padrão não vão para os outros aparelhos, e esse sync traz de volta as configurações deles.
- **Para desligar**: *Sync automático* em `9 Config.`, ou `anicli config set auto_sync false`. Cada aparelho tem o seu ajuste. A mesma linha diz quando foi o último, ou o que falta para ele acontecer.

## Som ao terminar

Uma transferência que termina, ou que falha e não será mais tentada sozinha, toca o som do terminal. As que você cancela não tocam. Vale para a aba `8 Transf.` e para os comandos que transferem (`download`, `stream`, `upload`, `fila run`…).

- **No Android (Termux)**: o Termux só toca ou vibra enquanto está na tela. Para o aviso chegar com ele em segundo plano, instale o app [Termux:API](https://f-droid.org/packages/com.termux.api/) e o comando dele (`pkg install termux-api`): o aniCLI passa a mandar uma notificação com som, que diz o que terminou. Sem eles, vale o som do terminal, que no Termux vem como vibração; para ouvir um bipe, ponha `bell-character = beep` em `~/.termux/termux.properties`.
- **No Windows**: nem som, nem notificação, também no WSL. Se você usa o aniCLI do WSL por SSH, no celular por exemplo, o som sai só lá, mesmo com a mesma sessão do `tmux` aberta no PC.
- **Para desligar**: **Som ao terminar** em `9 Config.`, ou `anicli config set sound false`. Cada aparelho tem o seu ajuste.

## Quando não cabe no disco

Antes de um download, de uma restauração ou de uma mesclagem salva em pasta, o aniCLI soma o que falta gravar e vê se cabe no disco de destino. O que já está lá não conta, nem a parte já baixada de um arquivo.

- **Na TUI**, a janela diz se cabe antes de você confirmar:
  - **Download** (`d`): ela soma o tamanho das pastas na hora. Se talvez não caiba tudo, `Enter` traz o que couber, em arquivos inteiros e na ordem.
  - **Restauração** (`r` na aba `6 Remoto`): se só uma parte cabe, ela diz quantos arquivos vêm, e `Enter` traz esses.
  - **Mesclagem** (`M`), no passo "Conferir pares": se não couber, ela não começa. `Espaço` tira episódios.
- **Quando a janela ainda não sabe** (um contêiner que não foi aberto, uma soma que não terminou), a transferência confere assim que lê a lista de arquivos. Se não couber, ela para sem gravar nada e fica na aba `8 Transf.`: `r` traz o que couber, e `x` descarta. Depois de abrir espaço, `r` de novo traz o resto.
- **Na linha de comando**, sem espaço para tudo nada vem. `--what-fits` traz o que couber, em `download`, `remote restore`, `decrypt`, `nyaa download`, `tosho download`, `mal download` e `fila run`.
- **Durante a transferência**, o disco é visto de novo de tempos em tempos. Se outro programa o encheu, ela para antes de lotá-lo. O que já está completo fica.
- **Ao assistir um torrent**, os episódios ficam na pasta temporária (`temp_dir`) enquanto a janela ▶ está aberta ou em segundo plano. Se o próximo não cabe, o aniCLI apaga os que você já deixou para trás, a partir do mais antigo; voltar a um deles o baixa de novo. Quem enviou o episódio costuma desligar quando você já tem tudo, e o aniCLI chama os mesmos peers outra vez. Se outro programa encher o disco no meio de um episódio, só vem o trecho que toca. Com menos de 256 MiB livres nada mais é baixado: toca o que já chegou, e o resto vem quando houver espaço de novo.
- **Um arquivo maior que o disco também toca** (um filme de 80 GB, por exemplo): só fica no disco o trecho em volta do ponto em que você está, e o que já passou é apagado, do mais antigo para o mais novo. Voltar pouco não custa nada; voltar muito, ou assistir de novo, baixa outra vez. Bastam 512 MiB livres. Com menos ele não abre, e a janela ▶, a aba `8 Transf.` e o rodapé dizem por quê. Quanto mais espaço houver, mais fica pronto à frente. Se dois aparelhos assistem ao mesmo tempo, o espaço é dividido entre eles. Numa pasta do Windows (`/mnt/c`), que não libera partes de um arquivo, ele precisa caber inteiro.
- **No WSL**, o disco do Linux é um arquivo dentro do Windows, e o Linux diz que tem espaço mesmo com o `C:` cheio. O aniCLI olha os dois, e deixa uma reserva no Windows (2 GiB, ou menos se já há pouco), também quando você salva direto numa pasta desse `C:`: sem espaço nenhum, o Windows trava e o disco do Linux para. Esse arquivo cresce, mas não encolhe sozinho: o que você apaga no Linux volta a ser usado por ele, e só volta para o Windows se você compactar o disco.
- **Com re-encode**, ninguém sabe antes quanto cada vídeo vai ocupar: os primeiros que ficam prontos dizem quanto esperar dos outros. Se talvez não caiba tudo, a transferência avisa (⚠ na aba `8 Transf.`, `Aviso:` na linha de comando) e continua. Um vídeo que não tem como caber não começa, e o que já está pronto fica. Os vídeos que as regras de codec deixam como estão contam inteiros, mas só na vez deles. No WSL, o re-encode e a mesclagem param quando sobra só a reserva do Windows.
- **Num envio com re-encode ou mesclagem**, todos os episódios ficam prontos na pasta temporária antes de o envio começar, porque o contêiner declara o tamanho logo no início. O aniCLI confere essa pasta e o remoto antes do primeiro episódio, entre um e outro e durante o re-encode:
  - Quando fica claro que não vai caber, ele para na hora, sem enviar nada, em vez de descobrir isso horas depois. No re-encode, "claro" é não caber nem com metade do tamanho esperado; antes disso ele só avisa.
  - Se falta espaço aqui, `temp_remote` (`--temp-remote`) guarda no remoto cada episódio pronto, e `temp_dir` (`--temp-dir`) usa outro disco.
  - A janela de envio (`s`) mostra o máximo que os temporários podem ocupar. A da mesclagem, em "Conferir pares", olha também o remoto, como faz `mux stream --dry-run`.

## Comparar fontes

`F` na TUI, ou `anicli compare` com duas ou mais fontes, mostra lado a lado o que cada versão tem. De cada uma é lido o cabeçalho de **um episódio** (um do meio: o primeiro e o último costumam ter duração dobrada); num torrent, só os pedaços de que ele precisa são baixados, e nada fica no disco.

- **O que aparece**: nota do `inspect` (★ na maior), quantos episódios e de quantos minutos (`10 de 12 ep, 24 min` quando faltam e o total da temporada é conhecido), codec, resolução e bits do vídeo, tamanho médio por vídeo, e os idiomas de áudio e legendas (`por ×2` são duas faixas).
- **O que comparar (TUI)**: os itens marcados, de qualquer aba, inclusive torrents. Com um item só, o `F` também procura o anime no Nyaa e no AnimeTosho, e `Enter` põe um lançamento achado na comparação. `f` muda a busca. Primeiro vêm os marcados no SeaDex, depois os completos, depois os episódios soltos (um só por lançamento), com mais seeders antes.
- **Edições diferentes**: se a duração dos episódios não bate com a da primeira fonte (uma Director's Cut junta dois episódios em um, por exemplo), a fonte aparece com `≠ Outra edição`, fica sem a ★ e não entra na sugestão. A ★ e o `mux` sugerido valem só entre fontes da mesma edição.
- **Do resultado ao `mux`**: o aniCLI já marca o melhor vídeo e, quando faltam nele, o áudio e as legendas em português de outra fonte. `v`, `a` e `l` mudam isso, e `Enter` abre a janela do `mux` preenchida. `d` e `s` baixam ou transmitem só a fonte em foco, `i` mostra a inspeção completa, `x` tira uma e `r` relê a que falhou.
- **Ao fundo**: `Esc` fecha a janela sem parar a leitura, e `F` no mesmo item a mostra de novo. O que já foi lido não é lido outra vez na mesma sessão. Um torrent sem quem o envie desiste em 3 minutos.
- **Na CLI**: em terminais de 120 colunas ou mais sai uma tabela, com uma fonte por linha; nos mais estreitos, um bloco por fonte. No fim vem o comando `anicli mux` sugerido. `--search` procura pelo nome da primeira fonte, `--query` pelo texto dado, `--top` diz quantos achados comparar, e `--json` serve para scripts.
- **Inspecionar um torrent**: `i` no Nyaa, no AnimeTosho ou num arquivo do Peek, e `anicli inspect nyaa:…`/`tosho:…`/magnet.

## Situação do backup

`D` na TUI (em qualquer aba), ou `anicli backup`, responde a três perguntas: o que você completou e não está no Drive, o que está lá pela metade e o que está lá duas vezes. Olhar não altera nada no remoto; só `x` apaga, e pergunta antes.

- **Como ele sabe**: lê o índice de cada `.tar.enc` de todos os remotos do backup, sem baixar os vídeos, e reconhece o anime e a temporada pelas pastas e pelos arquivos de dentro. O nome do contêiner não importa (`TNK.tar.enc` serve). A sua lista vem do MyAnimeList.
- **Seções** (`←→`): **Faltam** (pela sua nota, da maior para a menor), **Incompletos** (`✗` temporada que falta, `…` episódios que faltam, `?` pasta que não deu para reconhecer), **No backup**, **Repetidos**, **2ª cópia** (o que [falta copiar](#segunda-cópia-do-backup) para outro lugar) e **Não lidos** (outra senha, arquivo incompleto). Com pouca altura, como com o teclado do celular aberto, só a seção atual fica no topo, com o status do MAL ao lado, e `?` mostra as teclas.
- **Repetidos** tem dois grupos: as cópias iguais, com o espaço que ocupam à toa, e as temporadas guardadas em versões diferentes, com os episódios, o tamanho e a release de cada uma. `F` compara as versões (vídeo, áudio, legendas e nota). `✗ Sem ele, você perde…` avisa quando um contêiner tem algo que não está em outro. `Espaço` marca o que você pensa em apagar, e os avisos passam a contar com isso. `x` apaga.
- **De qual lista** (`Tab`): Completos, Vendo, Planejados ou Todos. Na CLI, `--status`.
- **Buscar o que falta**: `s` envia e `d` baixa só as temporadas que faltam, quando o anime tem uma pasta para cada uma no Anitsu; com vários marcados (`Espaço`), todos de uma vez. Se parte do anime já está num contêiner só dele, a janela de envio já vem com esse contêiner e esse remoto. O que não está no Anitsu é procurado no Nyaa com `f`.
- **As marcas**: `☁` é o que está no backup, e `☁½` o que está em parte: falta algum episódio, ou alguma temporada que você já viu ou começou. Dentro da pasta do anime, cada temporada tem a sua. No World Cloud, onde as pastas não têm o número do MAL, vale o título. As marcas aparecem ao abrir o aniCLI, com o que foi lido da última vez, e mudam depois de cada envio.
- **Quanto demora**: na primeira vez, uns segundos por contêiner; depois, só os novos e os alterados são lidos. `Esc` fecha a janela e a leitura continua. Contêineres das primeiras versões, sem índice, são percorridos arquivo por arquivo e podem levar vários minutos na primeira vez; se você sair no meio, a leitura continua de onde parou. Enquanto um contêiner não é lido, o que há nele aparece como se faltasse, e a janela avisa; o resto já aparece reconhecido.
- **Limites**: edições que não têm entrada própria no AniList (uma Director's Cut, por exemplo) aparecem como `?` em vez de contar como a temporada. Para o AniList só vai o número do anime.
- **Na CLI**: `--missing` mostra só o que falta e o que está incompleto, `--refresh` lê todos os contêineres de novo e `--json` serve para scripts.

## Juntar faixas de arquivos diferentes (`mux`)

- **Na TUI (tecla `M`)**: vá até o item que tem a imagem, `M` e `Enter`; `Esc`, vá até o que tem o áudio (em qualquer aba), `M` e `Enter`; idem para as legendas. O selo `mux VA` no topo mostra o que já foi escolhido. `v`/`a`/`l` põem o item direto em vídeo/áudio/legendas. Repita para somar fontes ao mesmo papel. Em cada fonte, `Enter` de novo devolve o item, `x` tira a última, `+` digita um alvo e, com vários marcados, `←→` escolhe um só. Preencha idiomas, atraso e saída (`salvar em pasta` ou `enviar .tar.enc`) e tecle `Enter`: a conferência roda ao fundo (`Esc` oculta, `x` cancela) e mostra os pares, com as faixas de cada episódio, avisos e o que ficou de fora. `Espaço` tira um episódio, `a` todos, e `t` abre a lista de faixas de todas as fontes, onde `Espaço` põe ou tira cada uma em todos os episódios e `d` marca a padrão (★); `Enter` põe a mesclagem na fila de Transferências. Com a janela vazia, `r` traz de volta as últimas fontes (o que já foi mesclado é pulado).
- **Predefinições**: guardam o que tirar das fontes (idiomas, o que manter do vídeo, faixa padrão, uma ou duas fontes), nunca as fontes. A `dual` já vem pronta: áudio `jpn` do vídeo (padrão) + `por` da outra fonte, e todas as legendas das duas (padrão `por`), com uma fonte só para áudio e legendas.
  - **Na TUI**: na primeira linha da janela, `←→` troca a predefinição, e a última usada volta sozinha nas próximas vezes. Com a `dual`, o caminho todo é `M` `Enter` no vídeo, `Esc`, `M` `Enter` no outro item e `Enter` para conferir e para mesclar. `Espaço` abre as opções dela para ajustar (o `*` no nome mostra que mudou), `s` salva com o nome que você digitar e `x` apaga uma salva.
  - **Na CLI**: `--preset dual`; as outras opções prevalecem sobre ela (`--preset dual --audio-default por`). `anicli mux presets` lista, `presets save <nome>` cria ou muda (ex.: `anicli mux presets save dual --audio-default por` deixa o português como padrão) e `presets rm <nome>` apaga, ou devolve a `dual` ao original. Vão junto na sincronização (`anicli sync`).
  - **O que faltar não trava**: se a outra fonte não tem o idioma pedido, ou só tem legendas, o episódio sai com o que há e um aviso. Se não tem nada do que foi pedido, ele não é mesclado.
- **Fontes**: `--video` dá a imagem, os capítulos e o nome dos arquivos; `--audio` e `--subs` dizem de onde vêm as outras faixas (sem um deles, ficam as do próprio vídeo). Todas aceitam qualquer alvo do `anicli`; `--subs` também aceita `.ass`, `.ssa`, `.srt`, `.vtt` e `.sup` soltos, vários por episódio (o idioma sai do nome, ex.: `ep01.pt-BR.srt`). As fontes (tipografia) das legendas vão junto, e legendas antigas em Windows-1252 viram UTF-8.
- **Várias fontes**: repita `--audio` e `--subs` e cada fonte soma as suas faixas ao mesmo episódio (ex.: dublagem em português de uma pasta e em inglês de outra, legendas de dois grupos). Uma fonte sem certo episódio só gera um aviso, desde que outra o tenha. Arquivos avulsos da mesma pasta contam como uma fonte só, a não ser que sejam do mesmo episódio. Faixas sem nome no mesmo idioma ganham o nome do grupo, para dar para distingui-las no player.
- **Pares**: pastas e torrents inteiros são casados por temporada e episódio (`S01E05`, `1x05`, ` - 05v2`, `Episódio 05`, `NCOP1`, `OVA 2`…). Um único vídeo e uma única fonte formam par mesmo com nomes diferentes. Tudo aparece na tela antes da mesclagem; o que ficou sem par, ou com dois arquivos possíveis dentro de uma mesma fonte, é listado com o motivo.
- **Idiomas**: `--audio-lang por,jpn` / `--subs-lang por` escolhem as faixas, a primeira como padrão. `--keep-audio` / `--keep-subs` mantêm também as do vídeo, depois das novas; com idiomas, só essas (`--keep-audio=jpn`). `--audio-default jpn` / `--subs-default por` dizem qual idioma vem primeiro e toca por padrão; uma faixa só de placas (forçada) nunca passa na frente da completa.
- **Faixas uma a uma**: `--dry-run` numera as faixas de todas as fontes, e `--audio-track` / `--subs-track` (repetíveis, no lugar de `--audio-lang` / `--subs-lang`) escolhem pelo número (`--subs-track 1,3`) ou por palavras do idioma e do nome (`--subs-track "por signs"`; vale para as do próprio vídeo quando nenhuma fonte tem a faixa), a primeira como padrão. Vale para todos os episódios; os que não têm a faixa são avisados.
- **Sincronia, medida pelo áudio**: na conferência, cada episódio compara o áudio das outras fontes com o do vídeo em três pontos (a 10%, 50% e 90%) e aplica o atraso que encontra, por episódio. Usa o japonês dos dois lados quando há; senão, outro idioma comum, ou uma dublagem contra o original, que batem pela música e pelos efeitos. A conferência lista o atraso de cada episódio ("Sincronia (medida pelo áudio)", ou `≈` na TUI). Se os pontos não concordam, os cortes são diferentes (cena a mais, comercial cortado): o aviso diz entre que minutos a sincronia muda, e o episódio fica de fora, porque um atraso só não o acerta. Na TUI, ele aparece desmarcado (`Espaço` o marca); no comando, `--different-cuts` o inclui. Nos dois casos, entra com o atraso do começo. Se nada bater (áudios diferentes demais, ou um vídeo sem áudio), o episódio entra sem atraso, com um aviso. Legendas soltas (`.ass`/`.srt`) não têm áudio para comparar. A medida lê uns 40 s de cada fonte por ponto, cerca de 2,5 s por episódio em arquivos locais.
- **Atraso fixo**: `--audio-delay` / `--subs-delay` (na TUI, o campo `Atraso (ms)`, que vazio fica em `auto`) deslocam em milissegundos (negativo adianta), com um valor para todas as fontes ou um por fonte, na ordem (`--audio-delay 0,250`), no lugar da medida. `0` desliga a medida sem deslocar.
- **Destino**: `mux download` usa o mesmo layout de `download` (`=> destino` também vale) e nunca substitui uma fonte: se o arquivo já for uma delas, salva ao lado como `nome [mux].mkv`. Episódios já mesclados são pulados (`--force`, ou "Refazer já mesclados" na TUI, refaz).
- **Envio**: `mux stream` precisa saber o tamanho exato antes de começar, então mescla todos os episódios primeiro: reserve espaço temporário para o lote, ou use `--temp-remote gdrive:.anicli-tmp` para manter só um por vez no disco. O espaço daqui e o do remoto são [conferidos antes e a cada episódio](#quando-não-cabe-no-disco). Se um episódio falhar, nada é enviado. Na TUI, os que não podem ser mesclados aparecem na conferência e ficam de fora do envio. Se o contêiner já existe no remoto, os episódios que ele tem não são mesclados de novo, e só os que faltam são adicionados (`--if-exists` ou `Se existir` na janela muda isso).
- **Nome dos arquivos**: vem do vídeo, sem o que deixa de ser verdade depois da mesclagem. A tag do grupo dá lugar à sua (`Tag no nome` na TUI, que fica lembrada, `--tag Eu` ou `anicli config set mux_tag Eu`; sem tag, a do grupo só sai), `v2` some, `[Dual-Audio]`/`[Multi-Audio]` segue os idiomas de áudio que o arquivo tem de fato, e o checksum, quando o nome traz um, é recalculado. Ex.: `[OZR] Kage - S01E01 (v2) (BD 1080p) [Dual-Audio] [DF94E169].mkv` com só o áudio japonês vira `[Eu] Kage - S01E01 (BD 1080p) [1A2B3C4D].mkv` (na conferência, `[CRC32]` marca o lugar dele). As pastas do release seguem as mesmas regras: `Kage S01 (v2) (BD 1080p) [Dual-Audio] [OZR]` vira `Kage S01 (BD 1080p) [Eu]`, e mantém `[Dual-Audio]` se algum episódio tiver os dois áudios. A pasta do anime, as de temporada e o que você escolher com `=> destino` ficam como estão.
- **Ordem dentro do arquivo**: cada fonte é lida por um FFmpeg próprio e o `anicli` intercala as faixas pelo tempo, para cada legenda ficar ao lado da cena em que aparece. (O FFmpeg sozinho atrasa uma das fontes quando a outra tem uma legenda com longos silêncios, como a de placas; o player lista a legenda, mas não a mostra.)
- **Download**: áudio e legendas ficam intercalados com a imagem dentro do arquivo de origem, então cada fonte é lida por inteiro, mesmo quando só o áudio dela interessa. Se uma fonte cair no meio, o episódio é tentado mais uma vez e, se falhar de novo, descartado, em vez de sair com o áudio cortado.

## Contêineres em partes

Um arquivo no Drive não pode crescer: antes, enviar um episódio novo trocava o contêiner inteiro por um só com ele. Agora, quando o contêiner já existe, o envio compara o que há nele com o que você pediu e manda só a diferença, num arquivo ao lado:

```
Letra F/Frieren.tar.enc          ← o primeiro envio, intocado
Letra F/Frieren.part2.tar.enc    ← o que foi adicionado depois
```

| `--if-exists` | Na TUI (`Se existir`) | O que faz |
|---|---|---|
| `add` (padrão) | adicionar | Envia os arquivos que faltam e os que têm outro tamanho; na leitura vale a cópia mais nova. Se nada falta, nada é enviado |
| `replace` | substituir | Envia tudo por cima e apaga as partes antigas. O que só existia no contêiner se perde: a TUI pergunta antes, a CLI não |
| `skip` (`--skip-existing`) | pular | Não envia nada se o contêiner existe |

### Antes de enviar

A janela de envio (`s`) procura sozinha o que já está no remoto e mostra embaixo o que o envio vai fazer:

```
Já existe em gdrive:
Letra F/Frieren.tar.enc
Vão 4 de 28 arquivos, 5.2 GiB. 1 deles já está lá com
outro tamanho
```

- "Contêiner novo" onde você esperava um que já existe costuma ser um nome digitado errado: dá para corrigir antes de enviar.
- O texto acompanha as escolhas: nome do contêiner, destino, senha, OST, re-encode, um contêiner por item e `Se existir`. Com "substituir", ele diz quantos arquivos só existem lá e se perdem; com "pular", quantos faltam.
- Também diz se o contêiner não abre com a senha, e se o que falta não cabe no remoto.
- Não é preciso esperar: `Enter` começa o envio a qualquer momento, e ele confere tudo de novo por conta própria.
- As capas não entram na conta. Com re-encode, o tamanho é o máximo ("até"), já que só se sabe depois.
- Em telas pequenas o texto encurta para as opções caberem; na última opção da janela ele aparece inteiro.
- Nada é baixado para isso, só as listas de arquivos. Um link magnet que o aniCLI nunca abriu precisa de alguém no torrent para dizer o que ele tem.

### Como funciona

- Vale para `stream`, `upload`, `mal stream`, `nyaa stream`, `tosho stream`, `mux stream` e para a TUI. Contêineres enviados por versões antigas (nome com espaços, fora da pasta da letra) são reconhecidos onde estão.
- `remote ls`, `peek`, `restore`, `play`, `inspect` e a aba Remoto mostram e leem as partes como um contêiner só. Renomear leva as partes junto. Cada parte também é um `.tar.enc` completo: com `openssl`, extraia uma por uma, na ordem.
- A comparação usa caminho e tamanho. Com re-encode ligado, só o caminho, já que o tamanho muda.
- Todas as partes usam a mesma senha. Se o contêiner não abre com a senha informada, ou está incompleto, nada é enviado.
- Se o Drive não responde à consulta, o envio para com erro, em vez de supor que o contêiner não existe.
- Uma parte estragada é avisada e deixada de fora; o resto continua legível, e o que ela tinha volta a contar como faltando.
- Se o primeiro arquivo sumir e só as partes ficarem, o próximo envio põe a primeira delas no lugar dele. Sem isso, os episódios antigos das partes esconderiam os que você mandou depois.

### Juntar em um arquivo só

`J` na aba Remoto, ou `anicli remote join`, faz das partes de um contêiner um arquivo só, com tudo o que elas têm. O que foi trocado por uma cópia mais nova não vai junto, então ele pode ficar menor. Não é preciso juntar para assistir ou restaurar: serve para arrumar a pasta e para livrar o espaço das cópias antigas.

- **A internet que gasta**: o contêiner inteiro é baixado e enviado de novo pelo aparelho em que o aniCLI roda, sem usar o disco. A exceção é quando a parte mais nova já tem tudo: aí as outras são apagadas, e nada é enviado.
- **O espaço**: o arquivo novo precisa caber ao lado dos antigos, que só são apagados no fim. Com mais de um remoto no backup, `←→` (`--to` na CLI) escolhe em qual ele fica; assim dá para juntar o que está numa conta cheia, e as partes podem estar em remotos diferentes.
- **Nada se perde no caminho**: o arquivo novo é enviado com outro nome e conferido (tamanho, MD5 quando o serviço informa, e a lista de arquivos), e só então toma o lugar dos antigos. Se a rede cair ou você cancelar antes disso, o contêiner fica como estava. Se parar durante a troca, ele continua inteiro, e juntar de novo termina sem enviar outra vez.
- **Os antigos** vão para a lixeira do Google Drive, que continua ocupando espaço até ser [esvaziada](#lixeira). `t` (`--no-trash` na CLI) apaga de vez, sempre depois de conferir o arquivo novo.
- **Precisa da senha**, porque tudo é decifrado e cifrado de novo na memória. Uma parte que não abre com ela, ou incompleta, fica como está, e a transferência avisa.
- **Enquanto junta**, dá para assistir: o que está tocando continua no arquivo novo, depois de uma pausa de alguns segundos na troca. Um envio para o mesmo anime espera a vez.

## Envios conferidos

Um contêiner estragado no caminho abriria normalmente, e o defeito só apareceria no dia em que você precisasse dele. Por isso tudo o que é enviado é conferido assim que chega: contêineres e partes, os episódios que esperam no `--temp-remote` e o pacote da sincronização.

- **Como**: o MD5 do que saiu daqui é comparado com o do que o Google Drive recebeu, sem baixar nada de volta. Quando são iguais, a aba `8 Transf.` e a CLI dizem "MD5 conferido".
- **Se chegou com defeito**: a cópia ruim vai para a lixeira e o envio é refeito na hora, uma vez, sem re-encodar nem mesclar tudo de novo. Num torrent enviado direto, o que já foi não está mais no disco: a transferência para, e a fila a recomeça em 1 minuto. Se acontecer duas vezes seguidas, a transferência para com erro e nada fica no lugar, para não contar como backup. Se não der para apagar a cópia ruim, o erro diz qual arquivo você precisa apagar.
- **Versão do `rclone`**: o 1.76 e os mais novos já comparam durante o envio, e a conferência não leva tempo nenhum. Os mais antigos não comparam: aí o aniCLI faz isso no fim, em alguns segundos. Se o serviço não responder nessa hora, o envio vale, com um aviso.
- **Outros serviços**: os que não informam o MD5 passam pela conferência que o `rclone` tiver para eles (outro tipo de soma, ou só o tamanho), e a mensagem não aparece. Com `--ignore-checksum` nas flags do `rclone`, nada é conferido.

## Apagar

`x` apaga na aba Remoto (contêineres, com as suas partes, ou pastas inteiras), na aba Local e na seção Repetidos do `D`. Vale para os marcados ou, sem nenhum, para o que está em foco.

- **Antes de perguntar**, a janela mostra o que vai embora e o que se perde. `✗` é o que não está em nenhum outro lugar do backup, `✓` é o que continua lá (e onde), e `!` é o que pode fazer falta, como aberturas e músicas. Com vários marcados, a conta é feita com todos juntos: duas cópias não garantem uma à outra. As cópias em que ela se apoia são conferidas no remoto naquele momento, porque outro aparelho pode ter apagado alguma.
- **No Google Drive**, vai para a lixeira: por 30 dias dá para [restaurar](#lixeira), mas até lá continua ocupando espaço. `t` muda para apagar de vez, que libera o espaço na hora. Outros serviços podem não ter lixeira, e a janela avisa. Remotos `crypt` e `alias` em cima do Drive também usam a lixeira dele.
- **No aparelho** não há lixeira. A janela compara os vídeos com o backup, para você saber se já estão guardados.
- **O que ele não apaga**: a pasta do backup, a pasta de downloads, a sua pasta pessoal, as pastas do próprio aniCLI, discos montados e qualquer pasta que tenha uma delas dentro. Também não apaga o que uma transferência ou o player está usando, nem o que mudou depois que a janela abriu.
- **O que ele avisa**: que a biblioteca abriu aquilo há pouco (alguém pode estar assistindo no celular), que a fila de transferências ainda precisa dele e, no aparelho, que ele fica fora da pasta de downloads.

### Lixeira

O que vai para a lixeira do Google Drive continua ocupando espaço por 30 dias. Para restaurar alguma coisa, ou liberar o espaço antes, abra `o` na aba Remoto e tecle `e` no remoto.

- **O que há nela**: a janela lê os contêineres que estão na lixeira e compara com o backup: `✗` são os que têm episódios que não estão no backup, `✓` os que são iguais ao que está nele, ou outra versão. O que não é do aniCLI aparece à parte. Um contêiner antigo, sem índice, pode levar minutos para ser lido, só na primeira vez.
- **Restaurar** (`R`): o contêiner em foco (`↑↓`), ou os que você marcou com `Espaço`, voltam para onde estavam. Antes, a janela avisa se outra parte do mesmo contêiner fica para trás, se já há outro arquivo no lugar, ou se a pasta foi apagada inteira: aí ela volta com tudo o que tinha.
- **Apagar só alguns** (`X`): some de vez só o que você escolheu, e o resto da lixeira fica. `A` marca todos os `✓`, que o backup já tem.
- **Esvaziar** (`S`) vale para a conta toda: vai embora também o que você apagou pelo site ou por outro programa. Num drive compartilhado, só o que foi apagado da pasta do backup. Não tem volta, por isso pergunta duas vezes. Se algo novo chegar lá com a janela aberta, nada é apagado, e ela pede para conferir de novo.
- **O espaço** é liberado aos poucos pelo Google, de minutos a alguns dias.

## Backup em vários remotos

Quando o espaço de um remoto acaba, ponha outro no backup, com `anicli remotes add gdrive2:Animes`, com `o` na aba Remoto ou em `9 Config.` › *Outros remotos do backup*. Ele precisa existir no `rclone` (`rclone config`), e a pasta é criada no primeiro envio. Com um remoto só, nada muda.

- **Juntos na leitura**: a aba Remoto, a biblioteca, `remote ls`, `peek`, `restore` e `play` mostram as pastas de todos como se fossem uma. Na aba Remoto, o que não está só no padrão traz o nome do remoto (`g2`, `gdrive+g2`). `remote ls gdrive2:Animes`, ou com `--remote`, lista só aquele.
- **Para onde vai um envio**: um anime novo vai para o remoto padrão (★). O que falta de um anime que já está no backup vai para onde ele recebeu a última parte. `--remote`, ou `←→` no destino da janela de envio, escolhe outro só para aquele envio.
- **Anime dividido**: as [partes](#contêineres-em-partes) de um contêiner podem ficar em remotos diferentes e abrem como um só. Se dois remotos já tinham o mesmo contêiner, os dois também contam como um. `--if-exists replace` deixa só o novo e apaga as partes antigas em todos os remotos.
- **Espaço**: o envio que não cabe para antes de começar e diz o que resolve: esvaziar a lixeira, se ela basta, ou os outros remotos em que ele cabe. Com re-encode, isso só aparece depois dos [primeiros episódios](#quando-não-cabe-no-disco). Um serviço que não informa o espaço recebe o envio sem essa conferência. Um remoto acima do limite, como uma conta que perdeu o plano pago, não aceita envio nenhum: a lista de remotos diz isso, e quanto dele está na [lixeira](#lixeira) (`e`).
- **Remoto fora do ar**: os outros continuam aparecendo e abrindo, com um aviso. Enviar, não: sem ver todos, não dá para saber o que já está no backup. Se ele não volta mais, tire-o com `anicli remotes rm`.
- **Renomear** mantém cada arquivo no remoto em que está. Para levar um anime de um para outro, [mova](#mover-para-outro-remoto).
- **Sync**: a lista de remotos é sincronizada; o acesso a eles (`rclone config`) não, e precisa ser feito em cada dispositivo. Trocar o padrão não muda o sync de lugar.

### Mover para outro remoto

`m` na aba Remoto, ou `anicli remote move`, leva contêineres (com todas as partes) ou pastas para o mesmo lugar em outro remoto do backup. Serve para abrir espaço numa conta cheia, e para pôr no mesmo remoto as partes de um anime dividido (para fazer delas um arquivo só, [junte](#juntar-em-um-arquivo-só)).

- **Antes de começar**, a janela mostra quanto vai, quanto espaço livre cada remoto tem e se cabe. `←→` escolhe o remoto.
- **Nada fica faltando no caminho**: cada arquivo é copiado, a cópia é conferida, e só então o original é apagado. Se já havia uma cópia lá, de uma mudança que parou, o MD5 dela também é comparado antes: se for outro, nada é apagado. Se a rede cair ou você cancelar, o anime continua inteiro e abre como antes, mesmo que as partes tenham ficado em remotos diferentes. Ao tentar de novo, os arquivos que já foram não vão outra vez; o que estava no meio recomeça.
- **Os originais** vão para a lixeira do Google Drive, que continua ocupando espaço até ser [esvaziada](#lixeira). `t` (`--no-trash` na CLI) apaga de vez, sempre depois de conferir a cópia.
- **A internet que gasta**: entre duas contas, os dados passam pelo aparelho em que o aniCLI roda. 20 GiB são 20 baixados e 20 enviados. Se as duas são do Google Drive e a de destino pode ver a pasta do backup (compartilhe-a no drive.google.com, como leitor), o Google copia direto. Durante a mudança, a transferência diz por qual dos dois caminhos está indo. Entre pastas da mesma conta, é na hora.
- **Enquanto move**, dá para assistir: o que está tocando passa a ser lido do novo lugar. Um envio para o mesmo anime espera a vez, e apagar ou renomear fica para depois.
- **Não precisa da senha**: os arquivos vão como estão, criptografados.
- **Limite do Google**: cada conta aceita uns 750 GiB de envios por dia. Quando ela chega lá, a transferência para e diz isso. No dia seguinte, `r` na aba `8 Transf.` continua.

## Segunda cópia do backup

Se a conta do backup se perder, vai tudo com ela. `C` na aba Remoto, ou `anicli backup copy`, copia os contêineres para um segundo lugar: um disco externo, ou outro serviço do `rclone`. As pastas e os arquivos ficam iguais aos do backup, então de lá também dá para espiar, tocar e restaurar.

- **Onde fica**: em *Segunda cópia do backup*, em `9 Config.`, ou com `anicli config set second_copy`. Vale uma pasta (`/mnt/d/Anime`; no WSL, também `D:\Anime`) ou uma pasta de um remoto (`outro:Anime`). Ela não faz parte do backup: só recebe o que você copia para lá, e cada aparelho tem a sua.
- **O que falta copiar**: a seção **2ª cópia** da janela `D` mostra o que ainda não está lá, a começar pelos animes com a sua maior nota no MyAnimeList. `Espaço` marca, `c` copia os marcados, `C` copia todos e `o` abre a segunda cópia na aba Remoto. Na CLI, `anicli backup copy` sem dizer quais também copia todos, nessa ordem.
- **Parar e continuar**: o que já está lá é pulado. Em um disco, um contêiner que ficou pela metade continua de onde parou, mesmo dias depois; em um remoto, só ele recomeça. Copiar tudo pode levar dias, então as outras transferências passam na frente, e a cópia continua depois delas.
- **Cada um é conferido no caminho**: o contêiner é aberto e lido até o fim. Se falta um arquivo ou se ele está cortado, a transferência diz qual, enquanto você ainda pode resolver. O MD5 do que chegou é comparado com o que o serviço diz ter. O que vai para um disco é relido dele, porque discos e cabos velhos erram sem avisar.
- **Nada se perde lá**: o que você apaga do backup continua na segunda cópia. Se um contêiner mudou no backup, o novo só toma o lugar do antigo depois de copiado e conferido, e só se o antigo não tiver nada a mais. Se tiver, ou se não der para saber, ele fica, e a transferência diz por quê; `t` na janela (`--replace` na CLI) troca assim mesmo. Um contêiner com defeito é copiado quando não há outro lá, porque pode ser o que resta dele, mas nunca toma o lugar de outro.
- **De um Google Drive para outro**: quando a conta de destino pode ver a pasta do backup, o Google copia direto, sem gastar a sua internet. Só que aí ninguém olha o contêiner por dentro. `p` na janela (`--check` na CLI) faz tudo passar pelo aparelho, para conferir. Se mais tarde `v` achar defeito em uma dessas cópias, a próxima lê o original, porque pode ser ele que está assim.
- **O espaço**: a janela mostra quanto vai e se cabe. O que não cabe fica de fora, a transferência diz o que foi, e os outros continuam.
- **Discos**:
  - Um disco desligado não é tomado por um vazio. Se a segunda cópia estava lá e a pasta aparece sem nada, a cópia para e pergunta se ele está ligado. Se você a esvaziou mesmo, `C` e `Enter` (`--anew` na CLI) copiam tudo de novo.
  - Discos em FAT32 não aceitam arquivos de mais de 4 GiB, que são quase todos os contêineres. Em exFAT ou NTFS, cabem.
  - No WSL, um disco ligado depois que o Linux abriu não aparece sozinho. O erro traz o comando que o monta.
- **Se um dia você precisar dela**: para usar a segunda cópia como backup, limpe `second_copy` e ponha a pasta em [Outros remotos do backup](#backup-em-vários-remotos). Dali em diante ela é um remoto como os outros, e `m` [leva o que há nela](#mover-para-outro-remoto) para uma conta nova.

### Conferir o que está guardado

`v` na janela do `C`, ou `anicli backup check`, lê contêineres até o fim sem guardar nada, e diz quais estão com defeito e o que falta neles. Do Google Drive, isso baixa o contêiner inteiro.

- **O que já foi conferido** e não mudou é pulado, o que inclui tudo o que passou pelo aparelho numa cópia. Por isso, conferir o backup inteiro (`anicli backup check`) pode ser feito aos poucos. `--again` lê também esses, a começar pelo que foi lido há mais tempo. Na janela, `v` lê de novo quando tudo o que você marcou já foi conferido, e ela diz há quanto tempo.
- **A segunda cópia**: `v` na seção **2ª cópia**, ou `anicli backup check --second --again`, lê tudo o que está lá e compara com o backup, ou com o que era quando foi copiado, se o original não estiver mais lá. Discos parados estragam aos poucos, então vale repetir de vez em quando. O que estiver com defeito volta para a lista do que falta copiar.
- **O que tem defeito** aparece com `✗` na seção **2ª cópia** e no fim de `anicli backup`, até ser trocado.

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

# Capas na TUI: decodificar + reduzir um pôster e desenhá-lo em meio-blocos/blocos,
# e codificá-lo como foto (BenchmarkGraphic*: Sixel, iTerm2 e Kitty, painel e visualizador V)
go test -run='^$' -bench=. -benchmem ./internal/termimg/
```

## Testes

```bash
go vet ./... && go test -race -timeout 30m ./...
```

Os de `internal/archive` usam o `rclone` de verdade e levam uns 10 minutos, que é quando o Go desiste sem o `-timeout`.
