# wishboard 💫

A collaborative Kanban board accessible via SSH, built with Go using the [Charmbracelet](https://charm.sh/) ecosystem.

![](assets/wishboard.png)

## Features

- **SSH Access** - Connect to your Kanban board from any terminal using SSH
- **Real-time Collaboration** - Multiple users can view and edit the board simultaneously
- **Persistent Storage** - Board data is stored in SQLite and persists across restarts
- **Terminal UI** - Beautiful TUI powered by Bubble Tea and Lipgloss
- **Vim-style Navigation** - Navigate with arrow keys or `h/j/k/l`

## Prerequisites

- Go 1.25 or later
- GCC (required for SQLite CGO compilation)

## Installation

```bash
# Clone the repository
git clone <repository-url>
cd wishboard

# Install dependencies
go mod download

# Build the application
go build -o wishboard
```

## Running the Server

```bash
# Run directly
go run main.go

# Or run the compiled binary
./wishboard
```

The server will:
1. Create an SSH host key at `.ssh/id_ed25519` (if it doesn't exist)
2. Initialize the SQLite database `kanban.db` with default columns
3. Start listening on `0.0.0.0:23234`

## Connecting to the Board

```bash
ssh localhost -p 23234
```

Or from another machine:
```bash
ssh <server-ip> -p 23234
```

## Controls

| Key | Action |
|-----|--------|
| `←` / `h` | Move to left column |
| `→` / `l` | Move to right column |
| `↑` / `k` | Move selection up |
| `↓` / `j` | Move selection down |
| `m` | Move card to next column (right) |
| `M` (Shift+M) | Move card to previous column (left) |
| `K` (Shift+K) | Move card up within column |
| `J` (Shift+J) | Move card down within column |
| `a` | Add new card to current column |
| `d` / `x` | Delete selected card |
| `q` / `Ctrl+C` | Quit |

## Default Board Structure

The board initializes with four columns:
- **Backlog** - Tasks waiting to be started
- **In Progress** - Tasks currently being worked on
- **Review** - Tasks ready for review
- **Done** - Completed tasks

## Data Persistence

All board data is stored in `kanban.db` (SQLite). The database schema includes:
- `columns` - Board columns with name and position
- `cards` - Cards with title, column reference, and position

## Tech Stack

- [Wish](https://github.com/charmbracelet/wish) - SSH server
- [Bubble Tea](https://github.com/charmbracelet/bubbletea) - TUI framework
- [Lipgloss](https://github.com/charmbracelet/lipgloss) - Terminal styling
- [Bubbles](https://github.com/charmbracelet/bubbles) - TUI components
- [go-sqlite3](https://github.com/mattn/go-sqlite3) - SQLite driver
