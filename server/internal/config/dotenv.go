package config

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// LoadDotEnv reads KEY=VALUE lines from the file at path into the process
// environment. It is a convenience for developers' machines: an installation
// gets its settings from Docker Compose and has no .env file inside the
// container.
//
// A variable that is already set keeps its value. A missing file is fine.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	defer f.Close()

	vars, err := parseDotEnv(f)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for _, kv := range vars {
		if _, set := os.LookupEnv(kv[0]); set {
			continue
		}
		if err := os.Setenv(kv[0], kv[1]); err != nil {
			return fmt.Errorf("%s: set %s: %w", path, kv[0], err)
		}
	}
	return nil
}

// parseDotEnv reads the simple format this project uses:
//
//	# a comment
//	GOOMCAFE_HTTP_ADDR=:8080
//	GOOMCAFE_LOG_LEVEL="debug"   # quotes are optional
//	export GOOMCAFE_ENV=dev
//
// Errors name the line number only. They never repeat the line, which may
// hold a secret.
func parseDotEnv(r io.Reader) ([][2]string, error) {
	var vars [][2]string
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if n == 1 {
			line = strings.TrimPrefix(line, "\ufeff") // Windows editors add this mark
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))

		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !envName.MatchString(key) {
			return nil, fmt.Errorf("line %d: expected NAME=value", n)
		}
		value = strings.TrimSpace(value)

		switch {
		case len(value) >= 2 && (value[0] == '"' || value[0] == '\''):
			end := strings.IndexByte(value[1:], value[0])
			if end < 0 {
				return nil, fmt.Errorf("line %d: the quote is not closed", n)
			}
			rest := strings.TrimSpace(value[end+2:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return nil, fmt.Errorf("line %d: unexpected text after the closing quote", n)
			}
			value = value[1 : end+1]
		default:
			if i := strings.Index(value, " #"); i >= 0 {
				value = strings.TrimSpace(value[:i])
			}
		}
		vars = append(vars, [2]string{key, value})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return vars, nil
}
