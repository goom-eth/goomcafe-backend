package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"goomcafe.et/server/internal/config"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stickers"
	"goomcafe.et/server/internal/tables"
)

const stickersUsage = `Usage:
  goomcafe stickers [BRANCH] > stickers.pdf

Writes the sticker sheet of a branch as a PDF, for printing: for each table
that is switched on, a sticker with the cafe's name, the QR code that opens
the table's guest page, and the table's number. Six stickers to an A4 page.

BRANCH is the branch's name; it may be left out when the cafe has one branch.
The PDF goes to standard output: send it to a file. Print it at 100% ("actual
size"), and replace the stickers of a table whose code was replaced since.
`

// stickersCmd runs "goomcafe stickers": it writes a branch's sticker sheet
// (GOO-125).
func stickersCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(stdout, stickersUsage)
		return 0
	}
	if len(args) > 1 || len(args) == 1 && strings.HasPrefix(args[0], "-") {
		fmt.Fprint(stderr, stickersUsage)
		return 2
	}
	if isTerminal(stdout) {
		fmt.Fprint(stderr, "goomcafe: the sheet is a PDF: send it to a file, as in \"goomcafe stickers > stickers.pdf\"\n")
		return 2
	}
	branch := ""
	if len(args) == 1 {
		branch = args[0]
	}

	cfg, err := config.FromEnv()
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: the configuration is not valid:\n%v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	database, err := db.Open(ctx, cfg.DatabaseURL.Reveal(), db.Options{MaxConns: 2})
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: cannot use the database: %v\n", err)
		return 1
	}
	defer database.Close()
	if err := checkDatabaseVersion(ctx, database); err != nil {
		fmt.Fprintf(stderr, "goomcafe: %v\n", err)
		return 1
	}

	sheet, err := tables.StickerSheet(ctx, database, cfg.PublicURL, branch)
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: %v\n", err)
		return 1
	}
	out := bufio.NewWriter(stdout)
	if err := stickers.Write(out, sheet); err != nil {
		fmt.Fprintf(stderr, "goomcafe: %v\n", err)
		return 1
	}
	if err := out.Flush(); err != nil {
		fmt.Fprintf(stderr, "goomcafe: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "the sticker sheet of %s: %d stickers, for %s\n", sheet.Branch, len(sheet.Tables), cfg.PublicURL)
	return 0
}
