package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/log"
	"github.com/charmbracelet/ssh"
	"github.com/charmbracelet/wish"
	"github.com/charmbracelet/wish/activeterm"
	"github.com/charmbracelet/wish/bubbletea"
	"github.com/charmbracelet/wish/logging"
	_ "github.com/mattn/go-sqlite3"
)

const host = "0.0.0.0"
const port = "23234"

var board *SharedBoard

func main() {
	var err error
	board, err = NewSharedBoard("kanban.db")
	if err != nil {
		log.Fatal("Could not initialize board", "error", err)
	}
	defer board.Close()

	s, err := wish.NewServer(
		wish.WithAddress(net.JoinHostPort(host, port)),
		wish.WithHostKeyPath(".ssh/id_ed25519"),
		wish.WithMiddleware(
			bubbletea.Middleware(teaHandler),
			activeterm.Middleware(),
			logging.Middleware(),
		),
	)
	if err != nil {
		log.Fatal("Could not start server", "error", err)
	}

	done := make(chan os.Signal, 1)
	signal.Notify(done, os.Interrupt, syscall.SIGINT, syscall.SIGTERM)

	log.Info("Starting SSH server", "host", host, "port", port)
	go func() {
		if err = s.ListenAndServe(); err != nil && !errors.Is(err, ssh.ErrServerClosed) {
			log.Error("Could not start server", "error", err)
			done <- nil
		}
	}()

	<-done
	log.Info("Stopping SSH server")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil && !errors.Is(err, ssh.ErrServerClosed) {
		log.Error("Could not stop server", "error", err)
	}
}

// SharedBoard manages persistent storage and broadcasts updates to all clients
type SharedBoard struct {
	db        *sql.DB
	mu        sync.RWMutex
	clients   map[chan BoardUpdate]struct{}
	clientsMu sync.RWMutex
}

type BoardUpdate struct {
	Columns []Column
}

type Card struct {
	ID    int
	Title string
}

type Column struct {
	ID    int
	Name  string
	Cards []Card
}

func NewSharedBoard(dbPath string) (*SharedBoard, error) {
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		return nil, err
	}

	sb := &SharedBoard{
		db:      db,
		clients: make(map[chan BoardUpdate]struct{}),
	}

	if err := sb.initSchema(); err != nil {
		return nil, err
	}

	return sb, nil
}

func (sb *SharedBoard) initSchema() error {
	schema := `
	CREATE TABLE IF NOT EXISTS columns (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		position INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS cards (
		id INTEGER PRIMARY KEY,
		title TEXT NOT NULL,
		column_id INTEGER NOT NULL,
		position INTEGER NOT NULL,
		FOREIGN KEY (column_id) REFERENCES columns(id)
	);
	`
	if _, err := sb.db.Exec(schema); err != nil {
		return err
	}

	var count int
	sb.db.QueryRow("SELECT COUNT(*) FROM columns").Scan(&count)
	if count == 0 {
		sb.seedData()
	}
	return nil
}

func (sb *SharedBoard) seedData() {
	cols := []string{"Backlog", "In Progress", "Review", "Done"}
	for i, name := range cols {
		sb.db.Exec("INSERT INTO columns (name, position) VALUES (?, ?)", name, i)
	}
	sb.db.Exec("INSERT INTO cards (title, column_id, position) VALUES (?, 1, 0)", "Design mockups")
	sb.db.Exec("INSERT INTO cards (title, column_id, position) VALUES (?, 1, 1)", "Write specs")
	sb.db.Exec("INSERT INTO cards (title, column_id, position) VALUES (?, 2, 0)", "Implement auth")
	sb.db.Exec("INSERT INTO cards (title, column_id, position) VALUES (?, 4, 0)", "Setup repo")
}

func (sb *SharedBoard) Close() error {
	return sb.db.Close()
}

func (sb *SharedBoard) Subscribe() chan BoardUpdate {
	ch := make(chan BoardUpdate, 10)
	sb.clientsMu.Lock()
	sb.clients[ch] = struct{}{}
	sb.clientsMu.Unlock()
	return ch
}

func (sb *SharedBoard) Unsubscribe(ch chan BoardUpdate) {
	sb.clientsMu.Lock()
	delete(sb.clients, ch)
	close(ch)
	sb.clientsMu.Unlock()
}

func (sb *SharedBoard) broadcast() {
	cols := sb.getColumnsUnsafe()
	update := BoardUpdate{Columns: cols}

	sb.clientsMu.RLock()
	defer sb.clientsMu.RUnlock()
	for ch := range sb.clients {
		select {
		case ch <- update:
		default:
		}
	}
}

func (sb *SharedBoard) GetColumns() []Column {
	sb.mu.RLock()
	defer sb.mu.RUnlock()
	return sb.getColumnsUnsafe()
}

func (sb *SharedBoard) getColumnsUnsafe() []Column {
	rows, _ := sb.db.Query("SELECT id, name FROM columns ORDER BY position")
	defer rows.Close()

	var columns []Column
	for rows.Next() {
		var col Column
		rows.Scan(&col.ID, &col.Name)
		col.Cards = sb.getCardsForColumn(col.ID)
		columns = append(columns, col)
	}
	return columns
}

func (sb *SharedBoard) getCardsForColumn(colID int) []Card {
	rows, _ := sb.db.Query("SELECT id, title FROM cards WHERE column_id = ? ORDER BY position", colID)
	defer rows.Close()

	var cards []Card
	for rows.Next() {
		var c Card
		rows.Scan(&c.ID, &c.Title)
		cards = append(cards, c)
	}
	return cards
}

func (sb *SharedBoard) AddCard(colID int, title string) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	var maxPos int
	sb.db.QueryRow("SELECT COALESCE(MAX(position), -1) FROM cards WHERE column_id = ?", colID).Scan(&maxPos)
	sb.db.Exec("INSERT INTO cards (title, column_id, position) VALUES (?, ?, ?)", title, colID, maxPos+1)
	sb.broadcast()
}

func (sb *SharedBoard) DeleteCard(cardID int) {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	sb.db.Exec("DELETE FROM cards WHERE id = ?", cardID)
	sb.broadcast()
}

func (sb *SharedBoard) MoveCard(cardID, toColID int) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	var maxPos int
	sb.db.QueryRow("SELECT COALESCE(MAX(position), -1) FROM cards WHERE column_id = ?", toColID).Scan(&maxPos)
	sb.db.Exec("UPDATE cards SET column_id = ?, position = ? WHERE id = ?", toColID, maxPos+1, cardID)
	sb.broadcast()
}

func (sb *SharedBoard) MoveCardUp(cardID, colID int) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	var currentPos int
	sb.db.QueryRow("SELECT position FROM cards WHERE id = ?", cardID).Scan(&currentPos)
	if currentPos == 0 {
		return
	}

	sb.db.Exec("UPDATE cards SET position = position + 1 WHERE column_id = ? AND position = ?", colID, currentPos-1)
	sb.db.Exec("UPDATE cards SET position = ? WHERE id = ?", currentPos-1, cardID)
	sb.broadcast()
}

func (sb *SharedBoard) MoveCardDown(cardID, colID int) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	var currentPos, maxPos int
	sb.db.QueryRow("SELECT position FROM cards WHERE id = ?", cardID).Scan(&currentPos)
	sb.db.QueryRow("SELECT MAX(position) FROM cards WHERE column_id = ?", colID).Scan(&maxPos)
	if currentPos >= maxPos {
		return
	}

	sb.db.Exec("UPDATE cards SET position = position - 1 WHERE column_id = ? AND position = ?", colID, currentPos+1)
	sb.db.Exec("UPDATE cards SET position = ? WHERE id = ?", currentPos+1, cardID)
	sb.broadcast()
}

// Bubble Tea model
type model struct {
	columns []Column
	colIdx  int
	cardIdx int
	width   int
	height  int
	adding  bool
	input   textinput.Model
	sub     chan BoardUpdate
	user    string
}

type boardUpdateMsg BoardUpdate

func teaHandler(s ssh.Session) (tea.Model, []tea.ProgramOption) {
	pty, _, _ := s.Pty()
	user := s.User()
	if user == "" {
		user = "anonymous"
	}
	return initialModel(pty.Window.Width, pty.Window.Height, user), []tea.ProgramOption{tea.WithAltScreen()}
}

func initialModel(width, height int, user string) model {
	ti := textinput.New()
	ti.Placeholder = "New card title..."
	ti.CharLimit = 50

	sub := board.Subscribe()

	return model{
		columns: board.GetColumns(),
		width:   width,
		height:  height,
		input:   ti,
		sub:     sub,
		user:    user,
	}
}

func (m model) Init() tea.Cmd {
	return m.waitForUpdate()
}

func (m model) waitForUpdate() tea.Cmd {
	return func() tea.Msg {
		update, ok := <-m.sub
		if !ok {
			return nil
		}
		return boardUpdateMsg(update)
	}
}

type keyMap struct {
	Left, Right, Up, Down, MoveRight, MoveLeft, MoveUp, MoveDown, Add, Delete, Enter, Escape, Quit key.Binding
}

var keys = keyMap{
	Left:      key.NewBinding(key.WithKeys("left", "h")),
	Right:     key.NewBinding(key.WithKeys("right", "l")),
	Up:        key.NewBinding(key.WithKeys("up", "k")),
	Down:      key.NewBinding(key.WithKeys("down", "j")),
	MoveRight: key.NewBinding(key.WithKeys("m")),
	MoveLeft:  key.NewBinding(key.WithKeys("M")),
	MoveUp:    key.NewBinding(key.WithKeys("K")),
	MoveDown:  key.NewBinding(key.WithKeys("J")),
	Add:       key.NewBinding(key.WithKeys("a")),
	Delete:    key.NewBinding(key.WithKeys("d", "x")),
	Enter:     key.NewBinding(key.WithKeys("enter")),
	Escape:    key.NewBinding(key.WithKeys("esc")),
	Quit:      key.NewBinding(key.WithKeys("q", "ctrl+c")),
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case boardUpdateMsg:
		m.columns = msg.Columns
		m.colIdx = clamp(m.colIdx, 0, max(0, len(m.columns)-1))
		if len(m.columns) > 0 {
			m.cardIdx = clamp(m.cardIdx, 0, max(0, len(m.columns[m.colIdx].Cards)-1))
		}
		return m, m.waitForUpdate()

	case tea.KeyMsg:
		if m.adding {
			switch {
			case key.Matches(msg, keys.Escape):
				m.adding = false
				m.input.Reset()
			case key.Matches(msg, keys.Enter):
				if m.input.Value() != "" && len(m.columns) > 0 {
					board.AddCard(m.columns[m.colIdx].ID, m.input.Value())
				}
				m.adding = false
				m.input.Reset()
			default:
				var cmd tea.Cmd
				m.input, cmd = m.input.Update(msg)
				return m, cmd
			}
			return m, nil
		}

		switch {
		case key.Matches(msg, keys.Quit):
			board.Unsubscribe(m.sub)
			return m, tea.Quit
		case key.Matches(msg, keys.Left):
			if m.colIdx > 0 {
				m.colIdx--
				m.cardIdx = clamp(m.cardIdx, 0, max(0, len(m.columns[m.colIdx].Cards)-1))
			}
		case key.Matches(msg, keys.Right):
			if m.colIdx < len(m.columns)-1 {
				m.colIdx++
				m.cardIdx = clamp(m.cardIdx, 0, max(0, len(m.columns[m.colIdx].Cards)-1))
			}
		case key.Matches(msg, keys.Up):
			if m.cardIdx > 0 {
				m.cardIdx--
			}
		case key.Matches(msg, keys.Down):
			if len(m.columns) > 0 && m.cardIdx < len(m.columns[m.colIdx].Cards)-1 {
				m.cardIdx++
			}
		case key.Matches(msg, keys.MoveRight):
			if len(m.columns) > 0 && len(m.columns[m.colIdx].Cards) > 0 && m.colIdx < len(m.columns)-1 {
				card := m.columns[m.colIdx].Cards[m.cardIdx]
				board.MoveCard(card.ID, m.columns[m.colIdx+1].ID)
				m.colIdx++
				m.cardIdx = max(0, len(m.columns[m.colIdx].Cards)-1)
			}
		case key.Matches(msg, keys.MoveLeft):
			if len(m.columns) > 0 && len(m.columns[m.colIdx].Cards) > 0 && m.colIdx > 0 {
				card := m.columns[m.colIdx].Cards[m.cardIdx]
				board.MoveCard(card.ID, m.columns[m.colIdx-1].ID)
				m.colIdx--
				m.cardIdx = max(0, len(m.columns[m.colIdx].Cards)-1)
			}
		case key.Matches(msg, keys.MoveUp):
			if len(m.columns) > 0 && len(m.columns[m.colIdx].Cards) > 0 && m.cardIdx > 0 {
				card := m.columns[m.colIdx].Cards[m.cardIdx]
				board.MoveCardUp(card.ID, m.columns[m.colIdx].ID)
				m.cardIdx--
			}
		case key.Matches(msg, keys.MoveDown):
			if len(m.columns) > 0 && len(m.columns[m.colIdx].Cards) > 0 && m.cardIdx < len(m.columns[m.colIdx].Cards)-1 {
				card := m.columns[m.colIdx].Cards[m.cardIdx]
				board.MoveCardDown(card.ID, m.columns[m.colIdx].ID)
				m.cardIdx++
			}
		case key.Matches(msg, keys.Add):
			m.adding = true
			m.input.Focus()
			return m, textinput.Blink
		case key.Matches(msg, keys.Delete):
			if len(m.columns) > 0 && len(m.columns[m.colIdx].Cards) > 0 {
				card := m.columns[m.colIdx].Cards[m.cardIdx]
				board.DeleteCard(card.ID)
				m.cardIdx = clamp(m.cardIdx, 0, max(0, len(m.columns[m.colIdx].Cards)-2))
			}
		}
	}
	return m, nil
}

func (m model) View() string {
	if len(m.columns) == 0 {
		return "Loading..."
	}

	colWidth := (m.width - 2) / len(m.columns)
	if colWidth < 20 {
		colWidth = 20
	}

	colStyle := lipgloss.NewStyle().
		Width(colWidth-2).
		Padding(0, 1).
		MarginRight(1)

	headerStyle := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("212")).
		MarginBottom(1)

	cardStyle := lipgloss.NewStyle().
		Padding(0, 1).
		MarginBottom(1)

	selectedCard := cardStyle.Background(lipgloss.Color("62")).Foreground(lipgloss.Color("230"))
	normalCard := cardStyle.Background(lipgloss.Color("236")).Foreground(lipgloss.Color("252"))

	var cols []string
	for i, col := range m.columns {
		header := headerStyle.Render(fmt.Sprintf("%s (%d)", col.Name, len(col.Cards)))
		var cards []string
		for j, c := range col.Cards {
			style := normalCard
			if i == m.colIdx && j == m.cardIdx {
				style = selectedCard
			}
			cards = append(cards, style.Width(colWidth-4).Render(c.Title))
		}
		if len(cards) == 0 {
			cards = append(cards, lipgloss.NewStyle().Foreground(lipgloss.Color("240")).Render("(empty)"))
		}
		content := header + "\n" + lipgloss.JoinVertical(lipgloss.Left, cards...)
		cols = append(cols, colStyle.Render(content))
	}

	boardView := lipgloss.JoinHorizontal(lipgloss.Top, cols...)

	help := lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render(
		"←/→ columns • ↑/↓ cards • m/M move right/left • J/K reorder • a add • d delete • q quit",
	)

	if m.adding {
		help = m.input.View()
	}

	title := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212")).Render("📋 SSH Kanban Board")
	userInfo := lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Render(fmt.Sprintf("Connected as: %s", m.user))

	return fmt.Sprintf("\n%s  %s\n\n%s\n\n%s\n", title, userInfo, boardView, help)
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
