package tui

import (
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/backup"
)

// keyBind describes one action reachable from the keyboard. The same table
// drives the context-aware footer, the help screen, the inspector "Ações"
// list and the command palette, so documentation can never drift from the
// handlers again.
type keyBind struct {
	key   string // dispatch key in tea.KeyMsg.String() form ("enter", " ", "ctrl+p", "d")
	disp  string // how the key is shown ("Enter", "Espaço", "Ctrl+P")
	short string // footer label (≤ 8 cells); empty = not shown in footer
	desc  string // full description (help, palette, inspector)
}

type keySection struct {
	title string
	binds []keyBind
}

func kb(key, disp, short, desc string) keyBind {
	return keyBind{key: key, disp: disp, short: short, desc: desc}
}

var tabNames = [tabCount]string{"Acervo", "Buscar", "Catálogo", "MAL", "Listas", "Remoto", "Local", "Transferências", "Configurações"}

// contextBinds returns the actions of the current tab, most important first.
func (m *Model) contextBinds() []keyBind {
	switch m.tab {
	case TabBrowser:
		return []keyBind{
			kb("enter", "Enter", "Abrir", "Abrir pasta / marcar arquivo"),
			kb(" ", "Espaço", "Marcar", "Marcar/desmarcar item"),
			kb("d", "d", "Baixar", "Baixar (capa/OST/FFmpeg)"),
			kb("s", "s", "Stream", "Stream criptografado .tar.enc"),
			kb("P", "P", "Assistir", "Assistir no player (mpv/VLC/app) do episódio em foco em diante"),
			kb("b", "b", "", "Marcar como visto o episódio em foco, ou os marcados (de novo: desmarcar)"),
			kb("i", "i", "Info", "Inspecionar vídeo (nota de qualidade)"),
			kb("backspace", "Bksp", "Voltar", "Voltar à pasta pai"),
			kb("f", "f", "Filtrar", "Filtrar pasta atual"),
			kb("z", "z", "Tamanho", "Calcular tamanho total"),
			kb("a", "a", "", "Marcar todos da pasta"),
			kb("c", "c", "", "Limpar seleção"),
			kb("v", "v", "", "Baixar apenas capas"),
			kb("w", "w", "", "Salvar marcados como lista"),
			kb("o", "o", "", "Mostrar/ciclar local dos marcados"),
			kb("m", "m", "", "Editar entrada no MyAnimeList"),
			kb("r", "r", "", "Recarregar pasta"),
		}
	case TabSearch:
		if m.searchSource == searchTosho {
			return []keyBind{
				kb("enter", "Enter", "Arquivos", "Espiar arquivos da release"),
				kb(" ", "Espaço", "Marcar", "Marcar/desmarcar release"),
				kb("d", "d", "Baixar", "Baixar release (torrent)"),
				kb("s", "s", "Stream", "Stream da release para .tar.enc"),
				kb("P", "P", "Assistir", "Assistir release no player (baixa sob demanda)"),
				kb("i", "i", "Vídeo", "Inspecionar um episódio (codec, faixas, nota) sem baixar"),
				kb("f", "f", "Editar", "Editar busca (aid:<n> filtra por anime AniDB)"),
				kb("t", "t", "Anitsu", "Voltar à busca Anitsu + Catálogo"),
				kb("K", "K", "Ordem", "Trocar ordenação AnimeTosho"),
				kb("a", "a", "Anime", "Todas as releases deste anime (AniDB)"),
				kb("ctrl+s", "Ctrl+S", "", "Trocar fonte da busca (Anitsu, Nyaa, AnimeTosho)"),
				kb("]", "]", "", "Próxima página"),
				kb("[", "[", "", "Página anterior"),
				kb("z", "z", "", "Calcular tamanho"),
				kb("w", "w", "", "Salvar marcados como lista"),
				kb("r", "r", "", "Refazer busca (sem cache)"),
			}
		}
		if m.searchSource == searchNyaa {
			return []keyBind{
				kb("enter", "Enter", "Arquivos", "Espiar arquivos do torrent"),
				kb(" ", "Espaço", "Marcar", "Marcar/desmarcar torrent"),
				kb("d", "d", "Baixar", "Baixar torrent"),
				kb("s", "s", "Stream", "Stream do torrent para .tar.enc"),
				kb("P", "P", "Assistir", "Assistir torrent no player (baixa sob demanda)"),
				kb("i", "i", "Vídeo", "Inspecionar um episódio (codec, faixas, nota) sem baixar"),
				kb("f", "f", "Editar", "Editar busca"),
				kb("t", "t", "Anitsu", "Voltar à busca Anitsu + Catálogo"),
				kb("C", "C", "Categ.", "Trocar categoria Nyaa"),
				kb("T", "T", "Filtro", "Trocar filtro Nyaa (confiáveis…)"),
				kb("K", "K", "Ordem", "Trocar ordenação Nyaa"),
				kb("ctrl+s", "Ctrl+S", "", "Trocar fonte da busca (Anitsu, Nyaa, AnimeTosho)"),
				kb("]", "]", "", "Próxima página"),
				kb("[", "[", "", "Página anterior"),
				kb("z", "z", "", "Calcular tamanho"),
				kb("w", "w", "", "Salvar marcados como lista"),
				kb("r", "r", "", "Refazer busca"),
			}
		}
		return []keyBind{
			kb("enter", "Enter", "Abrir", "Abrir resultado no Acervo"),
			kb(" ", "Espaço", "Marcar", "Marcar/desmarcar resultado"),
			kb("d", "d", "Baixar", "Baixar (capa/OST/FFmpeg)"),
			kb("s", "s", "Stream", "Stream criptografado .tar.enc"),
			kb("P", "P", "Assistir", "Assistir no player externo"),
			kb("b", "b", "", "Marcar como visto o episódio em foco, ou os marcados (de novo: desmarcar)"),
			kb("f", "f", "Editar", "Editar texto da busca"),
			m.torrentSourceBind(),
			kb("i", "i", "Info", "Inspecionar vídeo"),
			kb("ctrl+s", "Ctrl+S", "", "Trocar fonte da busca (Anitsu, Nyaa, AnimeTosho)"),
			kb("o", "o", "", "Abrir local exato no Acervo"),
			kb("z", "z", "", "Calcular tamanho"),
			kb("v", "v", "", "Baixar apenas capas"),
			kb("w", "w", "", "Salvar marcados como lista"),
			kb("m", "m", "", "Editar entrada no MyAnimeList"),
			kb("r", "r", "", "Refazer busca na nuvem"),
			kb("c", "c", "", "Limpar seleção"),
		}
	case TabCatalog:
		return []keyBind{
			kb("enter", "Enter", "Abrir", "Abrir anime no Acervo"),
			kb(" ", "Espaço", "Marcar", "Marcar/desmarcar anime"),
			kb("d", "d", "Baixar", "Baixar (capa/OST/FFmpeg)"),
			kb("s", "s", "Stream", "Stream criptografado .tar.enc"),
			kb("P", "P", "Assistir", "Assistir anime no player externo"),
			kb("f", "f", "Gênero", "Filtrar por gênero, estúdio, tipo, ano e nota, e mudar a ordem"),
			kb("/", "/", "Filtrar", "Filtrar por nome"),
			kb("]", "]", "Letra+", "Próxima letra"),
			kb("[", "[", "", "Letra anterior"),
			kb("i", "i", "", "Inspecionar vídeo"),
			kb("o", "o", "", "Abrir local exato no Acervo"),
			kb("z", "z", "", "Calcular tamanho"),
			kb("v", "v", "", "Baixar apenas capas"),
			kb("w", "w", "", "Salvar marcados como lista"),
			kb("m", "m", "", "Editar entrada no MyAnimeList"),
			kb("r", "r", "", "Atualizar catálogo"),
			kb("c", "c", "", "Limpar seleção"),
		}
	case TabMAL:
		if !m.malConnected {
			return []keyBind{
				kb("enter", "Enter", "Conectar", "Conectar conta MyAnimeList"),
			}
		}
		return []keyBind{
			kb("enter", "Enter", "Abrir", "Abrir pasta no Acervo (ou editar)"),
			kb("m", "m", "Editar", "Editar status/nota/episódios no MAL"),
			kb(" ", "Espaço", "Marcar", "Marcar anime disponível (✓)"),
			kb("d", "d", "Baixar", "Baixar animes marcados"),
			kb("s", "s", "Stream", "Stream criptografado .tar.enc"),
			kb("o", "o", "Só ✓", "Mostrar só disponíveis no Anitsu"),
			kb("P", "P", "", "Assistir no player externo"),
			kb("S", "S", "Ordem", "Trocar ordenação"),
			kb("a", "a", "", "Filtro: Assistindo"),
			kb("p", "p", "", "Filtro: Planejado"),
			kb("C", "C", "", "Filtro: Completo"),
			kb("h", "h", "", "Filtro: Em pausa"),
			kb("x", "x", "", "Filtro: Dropado"),
			kb("t", "t", "", "Filtro: Todos"),
			kb("f", "f", "", "Filtrar por texto"),
			kb("O", "O", "", "Abrir local / buscar título"),
			kb("E", "E", "", "Exportar lista MAL"),
			kb("r", "r", "", "Sincronizar MAL e índices"),
			kb("z", "z", "", "Calcular tamanho"),
			kb("i", "i", "", "Inspecionar vídeo"),
			kb("c", "c", "", "Limpar seleção"),
		}
	case TabLists:
		return []keyBind{
			kb("enter", "Enter", "Carregar", "Carregar lista na seleção"),
			kb("d", "d", "Baixar", "Baixar itens da lista"),
			kb("s", "s", "Stream", "Stream (1 contêiner combinado)"),
			kb("S", "S", "Separ.", "Stream (1 contêiner por item)"),
			kb("P", "P", "", "Assistir itens da lista no player"),
			kb("n", "n", "Nova", "Nova lista a partir da seleção"),
			kb("x", "x", "Excluir", "Excluir lista"),
			kb("i", "i", "", "Importar lista (arquivo/URL)"),
			kb("E", "E", "", "Exportar lista"),
			kb("y", "y", "", "Sync criptografado do app"),
			kb("v", "v", "", "Baixar apenas capas"),
			kb("z", "z", "", "Calcular tamanho"),
			kb("o", "o", "", "Abrir 1º item no Acervo"),
			kb("r", "r", "", "Recarregar listas"),
		}
	case TabRemote:
		return []keyBind{
			kb("enter", "Enter", "Abrir", "Abrir pasta / espiar contêiner"),
			kb(" ", "Espaço", "Marcar", "Marcar contêiner .tar.enc"),
			kb("r", "r", "Restaurar", "Restaurar contêiner"),
			kb("P", "P", "Assistir", "Assistir vídeo, pasta ou contêiner no player (descriptografa sob demanda)"),
			kb("b", "b", "", "Marcar o vídeo em foco como visto (de novo: desmarcar); os do contêiner, dentro dele"),
			kb("i", "i", "Info", "Inspecionar vídeo dentro do contêiner"),
			kb("g", "g", "Remoto", "Trocar pasta/remoto rclone"),
			kb("backspace", "Bksp", "Subir", "Subir uma pasta"),
			kb("o", "o", "", "Remotos do backup: ver, adicionar, escolher o padrão, e a lixeira: restaurar ou esvaziar"),
			kb("p", "p", "", "Espiar contêiner (peek)"),
			kb("d", "d", "", "Baixar contêiner (descriptografar)"),
			kb("s", "s", "", "Re-stream para outro contêiner"),
			kb("v", "v", "", "Baixar capa"),
			kb("O", "O", "", "Baixar capa + OST"),
			kb("n", "n", "", "Nova pasta remota"),
			kb("R", "R", "", "Renomear arquivo/pasta"),
			kb("x", "x", "Apagar", "Apagar os contêineres marcados, ou o que está em foco (pergunta antes)"),
			kb("m", "m", "Mover", "Mover os contêineres marcados, ou o que está em foco, para outro remoto do backup"),
			kb("C", "C", "2ª cópia", "Copiar para a segunda cópia do backup (um disco, ou outro serviço), ou só conferir se está inteiro: os marcados, ou o que está em foco"),
			kb("J", "J", "Juntar", "Juntar em um arquivo só o contêiner que está em partes: os marcados, ou o que está em foco"),
			kb("f", "f", "", "Filtrar"),
			kb("u", "u", "", "Atualizar listagem"),
			kb("z", "z", "", "Calcular tamanho"),
			kb("c", "c", "", "Limpar seleção"),
		}
	case TabLocal:
		return []keyBind{
			kb("enter", "Enter", "Abrir", "Abrir pasta"),
			kb(" ", "Espaço", "Marcar", "Marcar arquivo/pasta local"),
			kb("s", "s", "Upload", "Upload criptografado .tar.enc"),
			kb("P", "P", "Assistir", "Assistir no player externo"),
			kb("b", "b", "", "Marcar como visto o episódio em foco, ou os marcados (de novo: desmarcar)"),
			kb("backspace", "Bksp", "Subir", "Subir uma pasta"),
			kb("n", "n", "Pasta", "Nova pasta"),
			kb("R", "R", "Renom.", "Renomear"),
			kb("x", "x", "Apagar", "Apagar os marcados, ou o que está em foco (pergunta antes)"),
			kb("+", "+", "", "Adicionar caminho manualmente"),
			kb("~", "~", "", "Ir para a pasta inicial"),
			kb("a", "a", "", "Marcar todos"),
			kb("f", "f", "", "Filtrar"),
			kb("i", "i", "", "Inspecionar vídeo"),
			kb("z", "z", "", "Calcular tamanho"),
			kb("w", "w", "", "Salvar marcados como lista"),
			kb("u", "u / r", "", "Atualizar listagem"),
			kb("c", "c", "", "Limpar seleção"),
		}
	case TabTransfers:
		if j := m.focusedJob(); j != nil && j.Kind == jobKindPlay && !j.Done {
			return []keyBind{
				kb("enter", "Enter", "Abrir", "Abrir reprodução ▶ (episódios e URLs)"),
				kb("x", "x", "Parar", "Parar reprodução (encerra o servidor)"),
				kb("c", "c", "Limpar", "Limpar concluídas"),
			}
		}
		return []keyBind{
			kb("p", "p", "Pausar", "Pausar/retomar transferência"),
			kb("r", "r", "De novo", "Tentar de novo o que falhou ou ficou da última vez"),
			kb("x", "x", "Cancelar", "Cancelar / remover da fila"),
			kb("u", "u", "Priorizar", "Subir na fila"),
			kb("c", "c", "Limpar", "Limpar concluídas"),
			kb("enter", "Enter", "", "Abrir reprodução ▶ (episódios e URLs)"),
		}
	case TabSettings:
		return []keyBind{
			kb("enter", "Enter", "Editar", "Editar/alternar opção"),
		}
	}
	return nil
}

// torrentSourceBind is the Anitsu search's 't' entry: it opens the torrent
// site used last.
func (m *Model) torrentSourceBind() keyBind {
	if m.torrentSourceForT() == searchTosho {
		return kb("t", "t", "Tosho", "Buscar releases no AnimeTosho")
	}
	return kb("t", "t", "Nyaa", "Buscar torrents no Nyaa")
}

// globalBinds are available on every tab (outside of text inputs/modals).
func globalBinds() []keyBind {
	return []keyBind{
		kb("ctrl+p", "Ctrl+P", "Cmds", "Paleta de comandos"),
		kb("/", "/", "Buscar", "Busca global (catálogo + nuvem)"),
		kb("e", "e", "Seleção", "Gerenciar seleção (destinos, layout)"),
		kb("?", "?", "Ajuda", "Ajuda completa"),
		kb("M", "M", "", "Juntar vídeo, áudio e legendas de fontes diferentes (mux)"),
		kb("F", "F", "", "Comparar fontes: vídeo, áudio, legendas, tamanho e nota dos marcados, ou do item em foco com o que há no Nyaa/AnimeTosho"),
		kb("D", "D", "", "Backup: o que falta da sua lista do MAL, o que está incompleto, o que está repetido e o que não tem segunda cópia"),
		kb("B", "B", "", "Biblioteca: ver o acervo e o backup no celular/TV (SMB ou WebDAV)"),
		kb("W", "W", "", "Continuar assistindo: o próximo episódio do que você está vendo, e o MAL"),
		kb("L", "L", "", "Lançamentos: o BD de uma temporada ou de um filme que você espera; o aniCLI procura, avisa quando sai e sugere o que esperar"),
		kb("H", "H", "", "Estatísticas: a sua lista do MAL, os seus gêneros e estúdios, o que você assistiu, o backup e as transferências"),
		kb("N", "N", "", "Buscar torrents no Nyaa"),
		kb("A", "A", "", "Buscar releases no AnimeTosho"),
		kb("I", "I", "", "Ver tudo do item em foco: nome completo, e a sinopse, os gêneros e o estúdio do anime"),
		kb("V", "V", "", "Ver ampliada a capa do anime ou do álbum em foco, também dentro de um contêiner (↑↓ navega)"),
		kb("Y", "Y", "", "Sync criptografado do app"),
		kb("U", "U", "", "Abrir arquivos locais"),
		kb("tab", "Tab", "", "Próxima aba"),
		kb("shift+tab", "Shift+Tab", "", "Aba anterior"),
		kb("q", "q", "Sair", "Sair do aniCLI"),
	}
}

func tabJumpBinds() []keyBind {
	out := make([]keyBind, 0, tabCount)
	for i := 0; i < tabCount; i++ {
		d := string(rune('1' + i))
		out = append(out, kb(d, d, "", "Ir para "+tabNames[i]))
	}
	return out
}

func navigationBinds() []keyBind {
	return []keyBind{
		kb("", "↑↓ / j k", "", "Mover cursor"),
		kb("", "PgUp PgDn", "", "Rolar página"),
		kb("", "g / G", "", "Início / fim da lista"),
		kb("", "Enter / →", "", "Abrir / confirmar"),
		kb("", "Bksp / ←", "", "Voltar (restaura o cursor)"),
		kb("", "Esc", "", "Limpar filtro / fechar janela"),
	}
}

func mouseBinds() []keyBind {
	return []keyBind{
		kb("", "Toque aba", "", "Trocar de aba"),
		kb("", "Toque linha", "", "Focar · toque duplo abre"),
		kb("", "Toque rodapé", "", "Executar o atalho tocado"),
		kb("", "Barra ⇅", "", "Abrir Transferências"),
		kb("", "Selo ● sel", "", "Abrir gerenciador de seleção"),
		kb("", "Roda/gesto", "", "Rolar listas e janelas"),
	}
}

// helpSections orders the help screen: current tab first, then globals.
func (m *Model) helpSections() []keySection {
	return []keySection{
		{title: "Esta aba — " + tabNames[m.tab], binds: m.contextBinds()},
		{title: "Global", binds: globalBinds()},
		{title: "Abas", binds: tabJumpBinds()},
		{title: "Navegação", binds: navigationBinds()},
		{title: "Mouse / Toque", binds: mouseBinds()},
		{title: "Marcas", binds: []keyBind{
			kb("", glyphChecked, "", "Marcado, para agir em vários de uma vez"),
			kb("", backup.Whole.String(), "", "No backup (D)"),
			kb("", backup.Part.String(), "", "No backup em parte: falta episódio, ou temporada que você já viu"),
			kb("", glyphOK, "", "Episódio visto (b marca e desmarca)"),
		}},
	}
}

// keyMsgFromString converts a keyBind.key back into a KeyMsg so the palette,
// footer taps and inspector can reuse the exact same handlers as the keyboard.
func keyMsgFromString(k string) tea.KeyMsg {
	switch k {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "backspace":
		return tea.KeyMsg{Type: tea.KeyBackspace}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		return tea.KeyMsg{Type: tea.KeyShiftTab}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "left":
		return tea.KeyMsg{Type: tea.KeyLeft}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case "pgup":
		return tea.KeyMsg{Type: tea.KeyPgUp}
	case "pgdown":
		return tea.KeyMsg{Type: tea.KeyPgDown}
	case "ctrl+f":
		return tea.KeyMsg{Type: tea.KeyCtrlF}
	case "ctrl+p":
		return tea.KeyMsg{Type: tea.KeyCtrlP}
	case "ctrl+s":
		return tea.KeyMsg{Type: tea.KeyCtrlS}
	case "ctrl+l":
		return tea.KeyMsg{Type: tea.KeyCtrlL}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
}
