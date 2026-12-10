package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"goomcafe.et/server/internal/config"
	"goomcafe.et/server/internal/keys"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/secretbox"
)

const keysUsage = `Usage:
  goomcafe keys status            which keys are stored, never their values
  goomcafe keys set goomverify    store the cafe's partner key at Goom Verify
  goomcafe keys set buzz          store the cafe's key at the buzz relay

"set" reads the key from standard input: type or paste it, then press Enter,
or send it through a pipe. It is sealed with GOOMCAFE_SECRET_KEY before it is
stored, replaces the one before, and is used from the next check or buzz on.
`

// keysCmd runs "goomcafe keys": it stores the cafe's keys to the outside,
// sealed, and says which are stored. A key is never printed.
func keysCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	set := len(args) == 2 && args[0] == "set"
	if !set && !(len(args) == 1 && args[0] == "status") {
		if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
			fmt.Fprint(stdout, keysUsage)
			return 0
		}
		fmt.Fprint(stderr, keysUsage)
		return 2
	}
	var key string
	if set {
		name := keys.Name(args[1])
		if !isKey(name) {
			fmt.Fprintf(stderr, "goomcafe: %v\n", keys.ErrUnknown)
			return 2
		}
		if isTerminal(stdin) {
			fmt.Fprintf(stderr, "Type or paste the %s key, then press Enter. It shows as it is typed: clear the screen afterwards.\n", name)
		}
		var err error
		if key, err = readKey(stdin); err != nil {
			fmt.Fprintf(stderr, "goomcafe: %v\n", err)
			return 2
		}
		if err := keys.Check(name, key); err != nil {
			fmt.Fprintf(stderr, "goomcafe: %v\n", err)
			return 2
		}
	}

	// The database and the key that seals what is stored there: nothing else.
	cfg, err := config.SecretsFromEnv()
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: the configuration is not valid:\n%v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	database, err := db.Open(ctx, cfg.URL.Reveal(), db.Options{MaxConns: 2})
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: cannot use the database: %v\n", err)
		return 1
	}
	defer database.Close()
	if err := checkDatabaseVersion(ctx, database); err != nil {
		fmt.Fprintf(stderr, "goomcafe: %v\n", err)
		return 1
	}
	store := keys.New(database, secretbox.New(cfg.SecretKey.Reveal()))

	if set {
		name := keys.Name(args[1])
		if err := store.Set(ctx, name, key); err != nil {
			fmt.Fprintf(stderr, "goomcafe: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "The %s key is stored, sealed. It is used from the next %s on.\n", name, use(name))
		return 0
	}
	failed := false
	for _, name := range keys.Names {
		_, err := store.Get(ctx, name)
		switch {
		case err == nil:
			fmt.Fprintf(stdout, "%-11s stored\n", name)
		case errors.Is(err, keys.ErrNotStored):
			fmt.Fprintf(stdout, "%-11s not stored: goomcafe keys set %s\n", name, name)
		case errors.Is(err, secretbox.ErrCannotOpen):
			fmt.Fprintf(stdout, "%-11s stored, but it does not open with this GOOMCAFE_SECRET_KEY: store it again\n", name)
			failed = true
		default:
			fmt.Fprintf(stderr, "goomcafe: %v\n", err)
			return 1
		}
	}
	if failed {
		return 1
	}
	return 0
}

func isKey(name keys.Name) bool {
	for _, n := range keys.Names {
		if n == name {
			return true
		}
	}
	return false
}

// use is what a key is used for, as the confirmation says it.
func use(name keys.Name) string {
	if name == keys.Buzz {
		return "buzz"
	}
	return "payment check"
}

// readKey reads the first line, without the spaces around it. A line longer
// than any key is refused without being read to its end.
func readKey(r io.Reader) (string, error) {
	line, err := bufio.NewReaderSize(r, 1024).ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return "", errors.New("the key is longer than any key")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the key: %w", err)
	}
	key := strings.TrimSpace(string(line))
	if key == "" {
		return "", errors.New("no key was given")
	}
	return key, nil
}

// isTerminal says whether r is a person's terminal, not a pipe or a file.
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
