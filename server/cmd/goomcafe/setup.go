package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"goomcafe.et/server/internal/config"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/setup"
)

// setupCmd runs "goomcafe setup": it creates the cafe and its owner in a
// database that has neither, and prints the owner's first password once.
func setupCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("goomcafe setup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		in  setup.Input
		vat string
	)
	fs.StringVar(&in.CafeName, "cafe", "", "the cafe's name (required)")
	fs.StringVar(&in.CafeAddress, "address", "", "the cafe's address")
	fs.StringVar(&in.Calendar, "calendar", "", `the calendar for dates on pages and reports: "ethiopian" or "gregorian" (required)`)
	fs.StringVar(&vat, "vat", "", `the VAT rate inside every price, in percent, such as "15" (required)`)
	fs.StringVar(&in.OwnerName, "owner", "", "the owner's name (required)")
	fs.StringVar(&in.OwnerPhone, "phone", "", `the owner's mobile number, which is his login, such as "0911234567" (required)`)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: goomcafe setup -cafe NAME -calendar ethiopian|gregorian -vat PERCENT -owner NAME -phone NUMBER [-address TEXT]

Creates the cafe and its owner in a database that has neither, and prints the
owner's first password once. Run "goomcafe migrate up" first.

`)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "goomcafe: setup takes flags only; %q is not one. A value with a space needs quotes.\n", fs.Arg(0))
		return 2
	}
	rate, err := percentToBasisPoints(vat)
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: the VAT rate: %v\n", err)
		return 2
	}
	in.VATRateBP = rate

	// Only the database's settings: setting up needs no other secret.
	cfg, err := config.DatabaseFromEnv()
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

	res, err := setup.Run(ctx, database, in)
	var bad *setup.InputError
	switch {
	case errors.As(err, &bad):
		fmt.Fprintf(stderr, "goomcafe: %v\n", bad)
		return 2
	case err != nil:
		fmt.Fprintf(stderr, "goomcafe: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, `The cafe is set up.

  The owner logs in with
    phone      %s
    password   %s

This password is shown now and never again: only its hash is stored. Give it
to the owner, and nobody else.
`, res.Login, res.Password)
	return 0
}

// percentToBasisPoints reads "15", "15.5" or "15%" as hundredths of a
// percent: 1500, 1550, 1500.
func percentToBasisPoints(s string) (int32, error) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%"))
	if s == "" {
		return 0, errors.New(`is required, in percent, such as "15"`)
	}
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > 2 {
		return 0, errors.New("has at most two digits after the point")
	}
	frac += strings.Repeat("0", 2-len(frac))
	if whole == "" {
		whole = "0"
	}
	w, err1 := strconv.ParseUint(whole, 10, 16)
	f, err2 := strconv.ParseUint(frac, 10, 16)
	if err1 != nil || err2 != nil {
		return 0, errors.New(`is not a number of percent, such as "15"`)
	}
	bp := w*100 + f
	if bp > 10000 {
		return 0, errors.New("must be between 0 and 100 percent")
	}
	return int32(bp), nil
}
