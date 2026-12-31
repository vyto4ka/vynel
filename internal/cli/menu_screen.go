package cli

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/vyto4ka/vynel/internal/termui"
)

// A navigation list has a cursor independent of its viewport. Only crossing the visible edge
// scrolls the list; moving onto the last visible row must never move that row to the top.
type menuScreen struct {
	title, description string
	items              []menuItem
	toggleable         map[string]bool
	width, height      int
	cursor, offset     int
	searching          bool
	query              string
	result             string
	toggled            bool
	back, quit         bool
}

func (s *menuScreen) Init() tea.Cmd { return nil }

func (s *menuScreen) filtered() []menuItem {
	if s.query == "" {
		return s.items
	}
	q := strings.ToLower(s.query)
	out := make([]menuItem, 0, len(s.items))
	for _, item := range s.items {
		if strings.Contains(strings.ToLower(item.text.title), q) ||
			strings.Contains(strings.ToLower(item.text.description), q) ||
			strings.Contains(strings.ToLower(item.value), q) {
			out = append(out, item)
		}
	}
	return out
}

func (s *menuScreen) header() string {
	width := max(10, s.width-4)
	desc := strings.Split(ansi.Wrap(s.description, width, ""), "\n")
	limit := max(1, s.height/3)
	if len(desc) > limit {
		desc = append(desc[:limit-1], "…")
	}
	th := termui.Theme()
	return th.Focused.Title.Render(ansi.Truncate(s.title, width, "…")) + "\n" +
		th.Focused.Description.Render(strings.Join(desc, "\n"))
}

func (s *menuScreen) rows() int {
	extra := 5
	if s.searching || s.query != "" {
		extra++
	}
	return max(1, s.height-lipgloss.Height(s.header())-extra)
}

func (s *menuScreen) keepVisible() {
	visible := s.filtered()
	if len(visible) == 0 {
		s.cursor, s.offset = 0, 0
		return
	}
	s.cursor = max(0, min(s.cursor, len(visible)-1))
	if s.cursor < s.offset {
		s.offset = s.cursor
	}
	if s.cursor >= s.offset+s.rows() {
		s.offset = s.cursor - s.rows() + 1
	}
	s.offset = max(0, min(s.offset, max(0, len(visible)-s.rows())))
}

func (s *menuScreen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		s.width, s.height = min(msg.Width, 120), msg.Height
	case tea.KeyMsg:
		visible := s.filtered()
		if s.searching {
			switch msg.Type {
			case tea.KeyCtrlC:
				s.quit = true
				return s, tea.Quit
			case tea.KeyEsc:
				s.searching = false
				s.query = ""
				s.cursor, s.offset = 0, 0
			case tea.KeyEnter:
				if len(visible) > 0 {
					s.result = visible[s.cursor].value
					return s, tea.Quit
				}
				s.searching = false
			case tea.KeyUp, tea.KeyCtrlP:
				s.cursor--
			case tea.KeyDown, tea.KeyCtrlN:
				s.cursor++
			case tea.KeyBackspace:
				if runes := []rune(s.query); len(runes) > 0 {
					s.query = string(runes[:len(runes)-1])
					s.cursor, s.offset = 0, 0
				} else {
					s.searching = false
				}
			case tea.KeySpace:
				s.query += " "
				s.cursor, s.offset = 0, 0
			case tea.KeyRunes:
				s.query += string(msg.Runes)
				s.cursor, s.offset = 0, 0
			}
			s.keepVisible()
			return s, nil
		}
		switch msg.String() {
		case "ctrl+c":
			s.quit = true
			return s, tea.Quit
		case "/":
			s.searching = true
			s.query = ""
			s.cursor, s.offset = 0, 0
		case "esc":
			if s.query != "" {
				s.query = ""
				s.cursor, s.offset = 0, 0
				break
			}
			s.back = true
			return s, tea.Quit
		case "left", "backspace":
			s.back = true
			return s, tea.Quit
		case "up", "k", "ctrl+p":
			s.cursor--
		case "down", "j", "ctrl+n", "tab":
			s.cursor++
		case "home", "g":
			s.cursor = 0
		case "end", "G":
			s.cursor = len(visible) - 1
		case "pgup", "ctrl+u":
			s.cursor -= s.rows()
		case "pgdown", "ctrl+d":
			s.cursor += s.rows()
		case " ":
			if len(visible) > 0 && s.toggleable[visible[s.cursor].value] {
				s.result = visible[s.cursor].value
				s.toggled = true
				return s, tea.Quit
			}
		case "enter", "right":
			if len(visible) > 0 {
				s.result = visible[s.cursor].value
				return s, tea.Quit
			}
		}
	}
	s.keepVisible()
	return s, nil
}

func (s *menuScreen) View() string {
	th := termui.Theme()
	lines := []string{s.header()}
	if s.searching || s.query != "" {
		suffix := ""
		if s.searching {
			suffix = "▌"
		}
		lines = append(lines, th.Focused.Title.Render("Поиск: ")+s.query+suffix)
	}
	lines = append(lines, "")
	visible := s.filtered()
	if len(visible) == 0 {
		lines = append(lines, th.Focused.Description.Render("  Ничего не найдено (Esc — сбросить поиск)"))
	} else {
		labels := menuLabels(visible, s.width)
		end := min(len(visible), s.offset+s.rows())
		for i := s.offset; i < end; i++ {
			prefix, label := "  ", labels[i]
			if i == s.cursor {
				prefix = th.Focused.SelectSelector.UnsetString().Render("> ")
				label = th.Focused.SelectedOption.Render(label)
			} else {
				label = th.Focused.Option.Render(label)
			}
			lines = append(lines, prefix+label)
		}
		if s.offset > 0 || end < len(visible) {
			lines = append(lines, th.Focused.Description.Render("↑/↓ — остальные пункты"))
		} else {
			lines = append(lines, "")
		}
	}
	body := th.Focused.Base.Render(strings.Join(lines, "\n"))
	var help string
	switch {
	case s.searching:
		help = "Поиск · ↑/↓ — выбрать · Enter — открыть · Esc — сбросить"
	case s.width < 70:
		help = "↑/↓ · Enter выбрать · Esc назад"
		if len(s.toggleable) > 0 {
			help += " · Пробел перекл."
		}
		if len(s.items) > 10 {
			help += " · / поиск"
		}
		help += " · Ctrl+C"
	default:
		help = "↑/↓ — выбрать · Enter — открыть"
		if len(s.toggleable) > 0 {
			help += " · Пробел — перекл."
		}
		if len(s.items) > 10 {
			help += " · / — поиск"
		}
		help += " · Esc — назад · Ctrl+C — выход"
	}
	return body + "\n\n" + th.Focused.Description.Render(help)
}

func (m *commandMenu) pick(title, description string, items []menuItem, selected string) (string, error) {
	v, _, err := m.pickToggle(title, description, items, selected, nil)
	return v, err
}

func (m *commandMenu) pickToggle(title, description string, items []menuItem, selected string, toggleable map[string]bool) (string, bool, error) {
	if m.selectToggle != nil {
		return m.selectToggle(title, description, items, selected, toggleable)
	}
	if m.selectItem != nil {
		v, err := m.selectItem(title, description, items, selected)
		return v, false, err
	}
	w, h := m.size()
	s := &menuScreen{title: title, description: description, items: items, toggleable: toggleable, width: w, height: h}
	if m.offsets != nil {
		s.offset = m.offsets[title]
	}
	for i, item := range items {
		if item.value == selected {
			s.cursor = i
		}
	}
	s.keepVisible()
	_, err := tea.NewProgram(s, tea.WithAltScreen(), tea.WithInput(m.in), tea.WithOutput(m.out), tea.WithContext(m.root.Context())).Run()
	if m.offsets == nil {
		m.offsets = map[string]int{}
	}
	m.offsets[title] = s.offset
	if m.root.Context().Err() != nil {
		return "", false, m.root.Context().Err()
	}
	if s.quit {
		return "", false, context.Canceled
	}
	if s.back {
		return "", false, errMenuBack
	}
	return s.result, s.toggled, err
}

// osc52Sequence builds a terminal clipboard escape sequence (OSC 52) without extra dependencies.
func osc52Sequence(text string) string {
	enc := base64.StdEncoding.EncodeToString([]byte(text))
	if os.Getenv("TMUX") != "" {
		return "\x1bPtmux;\x1b\x1b]52;c;" + enc + "\x07\x1b\\"
	}
	return "\x1b]52;c;" + enc + "\x07"
}

// Command output is a separate scrollable page, not text left underneath the next menu.
type menuOutput struct {
	title, body   string
	width, height int
	offset        int
	xOffset       int
	noWrap        bool
	copied        bool
	quit          bool
	printRaw      bool
	out           io.Writer
}

func (p *menuOutput) Init() tea.Cmd { return nil }
func (p *menuOutput) lines() []string {
	viewW := max(10, p.width-4)
	if !p.noWrap {
		return strings.Split(ansi.Hardwrap(p.body, viewW, true), "\n")
	}
	raw := strings.Split(p.body, "\n")
	out := make([]string, len(raw))
	for i, line := range raw {
		out[i] = ansi.Cut(line, p.xOffset, p.xOffset+viewW)
	}
	return out
}
func (p *menuOutput) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		p.width, p.height = min(msg.Width, 120), msg.Height
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			p.quit = true
			return p, tea.Quit
		case "c":
			if p.out != nil {
				_, _ = io.WriteString(p.out, osc52Sequence(p.body))
			}
			p.copied = true
			return p, nil
		case "w":
			p.noWrap = !p.noWrap
			if !p.noWrap {
				p.xOffset = 0
			}
			p.copied = false
		case "l":
			if !p.noWrap {
				p.noWrap = true
			}
			p.xOffset += 8
			p.copied = false
		case "h":
			if p.xOffset > 0 {
				p.xOffset = max(0, p.xOffset-8)
			}
			p.copied = false
		case "p":
			p.printRaw = true
			return p, tea.Quit
		case "enter", "esc", "left", "backspace":
			return p, tea.Quit
		case "down", "j":
			p.offset++
			p.copied = false
		case "up", "k":
			p.offset--
			p.copied = false
		case "pgdown", "ctrl+d":
			p.offset += max(1, p.height-5)
			p.copied = false
		case "pgup", "ctrl+u":
			p.offset -= max(1, p.height-5)
			p.copied = false
		case "home", "g":
			p.offset = 0
			p.copied = false
		case "end", "G":
			p.offset = len(p.lines())
			p.copied = false
		}
	}
	p.offset = max(0, min(p.offset, max(0, len(p.lines())-max(1, p.height-5))))
	return p, nil
}
func (p *menuOutput) View() string {
	th := termui.Theme()
	lines := p.lines()
	end := min(len(lines), p.offset+max(1, p.height-5))
	title := p.title
	if p.noWrap {
		title += " [без переноса]"
	}
	help := "↑/↓ — прокрутить · c — копировать · w — перенос · h/l — сдвиг · p — печать · Enter/Esc — назад"
	if p.width < 96 {
		help = "↑/↓ · c копир. · w перенос · h/l · p печать · Esc назад"
	}
	if p.copied {
		help += " · ✓ скопировано"
	}
	return th.Focused.Base.Render(th.Focused.Title.Render(title)+"\n\n"+strings.Join(lines[p.offset:end], "\n")) +
		"\n\n" + th.Focused.Description.Render(help)
}

func (m *commandMenu) outputPage(title, body string) error {
	if m.showText != nil {
		return m.showText(title, body)
	}
	w, h := m.size()
	p := &menuOutput{title: title, body: body, width: w, height: h, out: m.out}
	_, err := tea.NewProgram(p, tea.WithAltScreen(), tea.WithInput(m.in), tea.WithOutput(m.out), tea.WithContext(m.root.Context())).Run()
	if m.root.Context().Err() != nil {
		return m.root.Context().Err()
	}
	if p.quit {
		return context.Canceled
	}
	if p.printRaw {
		fmt.Fprintf(m.out, "\n%s\n%s\n\nНажмите Enter, чтобы вернуться в меню… ", title, body)
		_, _ = bufio.NewReader(m.in).ReadString('\n')
	}
	return err
}
