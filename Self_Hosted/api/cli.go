package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"
)

const cliUsage = `usage:
  avsm-api user add <username> [--password-stdin]
  avsm-api user passwd <username> [--password-stdin]
  avsm-api user disable <username>
  avsm-api user enable <username>
  avsm-api user list
  avsm-api token create --name <name>
  avsm-api token revoke <name>
  avsm-api token list

Run these inside the API container, for example:
  docker compose exec avsm-api /app/avsm-api user add alice
`

// cliIO is what the admin commands read from and write to.
type cliIO struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	// readSecret prompts on the terminal without echo. Nil when stdin is not
	// a terminal.
	readSecret func(prompt string) (string, error)
}

// cliError is a failure with a message for the administrator.
type cliError struct {
	code    int
	message string
}

func (e *cliError) Error() string { return e.message }

func usageError(format string, args ...any) error {
	return &cliError{code: 2, message: fmt.Sprintf(format, args...)}
}

func failf(format string, args ...any) error {
	return &cliError{code: 1, message: fmt.Sprintf(format, args...)}
}

// runAdminCommand is the entry point of the "user" and "token" subcommands.
func runAdminCommand(ctx context.Context, args []string) int {
	cio := cliIO{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr}
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		cio.readSecret = func(prompt string) (string, error) {
			fmt.Fprint(os.Stderr, prompt)
			b, err := term.ReadPassword(fd)
			fmt.Fprintln(os.Stderr)
			return string(b), err
		}
	}
	if len(args) < 3 || args[2] == "help" || args[2] == "--help" || args[2] == "-h" {
		fmt.Fprint(cio.stderr, cliUsage)
		return 2
	}
	store, closeStore, err := openCLIStore(ctx)
	if err != nil {
		fmt.Fprintf(cio.stderr, "avsm-api: %v\n", err)
		return 1
	}
	defer closeStore()
	return reportCLI(cio, runCLI(ctx, args, store, cio))
}

func reportCLI(cio cliIO, err error) int {
	if err == nil {
		return 0
	}
	var ce *cliError
	if errors.As(err, &ce) {
		fmt.Fprintf(cio.stderr, "avsm-api: %s\n", ce.message)
		if ce.code == 2 {
			fmt.Fprint(cio.stderr, "\n"+cliUsage)
		}
		return ce.code
	}
	fmt.Fprintf(cio.stderr, "avsm-api: %v\n", err)
	return 1
}

// openCLIStore connects as avsm_auth with API_AUTH_DATABASE_URL, which the
// API container already has.
func openCLIStore(ctx context.Context) (authStore, func(), error) {
	dsn := strings.TrimSpace(os.Getenv("API_AUTH_DATABASE_URL"))
	if dsn == "" {
		return nil, nil, errors.New("API_AUTH_DATABASE_URL is not set; run this command in the avsm-api container: docker compose exec avsm-api /app/avsm-api ...")
	}
	if err := validateDatabaseURL("API_AUTH_DATABASE_URL", dsn); err != nil {
		return nil, nil, err
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, nil, errors.New("could not configure the database connection")
	}
	db.SetMaxOpenConns(2)
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := runAuthSelfCheck(checkCtx, db); err != nil {
		db.Close()
		return nil, nil, fmt.Errorf("database check failed: %w", err)
	}
	return newPGAuthStore(db), func() { db.Close() }, nil
}

// cliArgs separates positional arguments from the flags the commands accept.
type cliArgs struct {
	positional    []string
	passwordStdin bool
	name          string
	nameSet       bool
}

func parseCLIArgs(args []string) (cliArgs, error) {
	var out cliArgs
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--password-stdin":
			out.passwordStdin = true
		case arg == "--name":
			if i+1 >= len(args) {
				return out, usageError("--name needs a value")
			}
			i++
			out.name, out.nameSet = args[i], true
		case strings.HasPrefix(arg, "--name="):
			out.name, out.nameSet = strings.TrimPrefix(arg, "--name="), true
		case strings.HasPrefix(arg, "-"):
			return out, usageError("unknown option %s", arg)
		default:
			out.positional = append(out.positional, arg)
		}
	}
	return out, nil
}

func runCLI(ctx context.Context, args []string, store authStore, cio cliIO) error {
	if len(args) < 3 {
		return usageError("missing command after %q", args[1])
	}
	group, command := args[1], args[2]
	parsed, err := parseCLIArgs(args[3:])
	if err != nil {
		return err
	}
	switch group + " " + command {
	case "user add", "user passwd":
		return cliSetPassword(ctx, store, cio, parsed, command == "add")
	case "user disable", "user enable":
		return cliSetDisabled(ctx, store, cio, parsed, command == "disable")
	case "user list":
		return cliListUsers(ctx, store, cio, parsed)
	case "token create":
		return cliCreateToken(ctx, store, cio, parsed)
	case "token revoke":
		return cliRevokeToken(ctx, store, cio, parsed)
	case "token list":
		return cliListTokens(ctx, store, cio, parsed)
	}
	return usageError("unknown command %q", group+" "+command)
}

func oneUsername(parsed cliArgs) (string, error) {
	if parsed.nameSet {
		return "", usageError("--name is only for token create")
	}
	if len(parsed.positional) != 1 {
		return "", usageError("give exactly one username")
	}
	name, err := normalizeUsername(parsed.positional[0])
	if err != nil {
		return "", usageError("%v", err)
	}
	return name, nil
}

// readNewPassword reads the new password from stdin (--password-stdin) or
// prompts twice on the terminal.
func readNewPassword(cio cliIO, parsed cliArgs, username string) (string, error) {
	var password string
	switch {
	case parsed.passwordStdin:
		line, err := bufio.NewReader(io.LimitReader(cio.stdin, 4096)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", failf("could not read the password from standard input")
		}
		password = strings.TrimRight(line, "\r\n")
	case cio.readSecret != nil:
		first, err := cio.readSecret("New password for " + username + ": ")
		if err != nil {
			return "", failf("could not read the password")
		}
		second, err := cio.readSecret("Repeat the password: ")
		if err != nil {
			return "", failf("could not read the password")
		}
		if first != second {
			return "", failf("the passwords do not match; nothing was changed")
		}
		password = first
	default:
		return "", usageError("no terminal to prompt for the password: run docker compose exec without -T, or pass --password-stdin")
	}
	if err := validateNewPassword(password, username); err != nil {
		return "", failf("%v; nothing was changed", err)
	}
	return password, nil
}

func cliSetPassword(ctx context.Context, store authStore, cio cliIO, parsed cliArgs, add bool) error {
	username, err := oneUsername(parsed)
	if err != nil {
		return err
	}
	var user userRecord
	if !add {
		var found bool
		if user, found, err = store.UserByName(ctx, username); err != nil {
			return err
		} else if !found {
			return failf("there is no user %q (see: avsm-api user list)", username)
		}
	}
	password, err := readNewPassword(cio, parsed, username)
	if err != nil {
		return err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	if add {
		if err := store.CreateUser(ctx, username, hash); errors.Is(err, errDuplicate) {
			return failf("user %q already exists; to set a new password use: avsm-api user passwd %s", username, username)
		} else if err != nil {
			return err
		}
		fmt.Fprintf(cio.stdout, "User %s added. They can sign in to the dashboard now.\n", username)
		return nil
	}
	ended, err := store.SetPassword(ctx, user.ID, hash, nil)
	if err != nil {
		return err
	}
	fmt.Fprintf(cio.stdout, "Password for %s changed. %s\n", username, sessionsEndedText(ended))
	return nil
}

func sessionsEndedText(n int64) string {
	switch n {
	case 0:
		return "They had no open sessions."
	case 1:
		return "Their 1 open session was ended (within 30 seconds on a running server)."
	}
	return fmt.Sprintf("Their %d open sessions were ended (within 30 seconds on a running server).", n)
}

func cliSetDisabled(ctx context.Context, store authStore, cio cliIO, parsed cliArgs, disable bool) error {
	if parsed.passwordStdin {
		return usageError("--password-stdin is only for user add and user passwd")
	}
	username, err := oneUsername(parsed)
	if err != nil {
		return err
	}
	found, ended, err := store.SetDisabled(ctx, username, disable)
	if err != nil {
		return err
	}
	if !found {
		return failf("there is no user %q (see: avsm-api user list)", username)
	}
	if disable {
		fmt.Fprintf(cio.stdout, "User %s disabled. %s\n", username, sessionsEndedText(ended))
	} else {
		fmt.Fprintf(cio.stdout, "User %s enabled.\n", username)
	}
	return nil
}

func formatCLITime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") }

func formatCLINullTime(t sql.NullTime, never string) string {
	if !t.Valid {
		return never
	}
	return formatCLITime(t.Time)
}

func noExtraArgs(parsed cliArgs) error {
	if len(parsed.positional) > 0 || parsed.nameSet || parsed.passwordStdin {
		return usageError("this command takes no arguments")
	}
	return nil
}

func cliListUsers(ctx context.Context, store authStore, cio cliIO, parsed cliArgs) error {
	if err := noExtraArgs(parsed); err != nil {
		return err
	}
	users, err := store.ListUsers(ctx)
	if err != nil {
		return err
	}
	if len(users) == 0 {
		fmt.Fprintln(cio.stdout, "No users yet. Add one with: avsm-api user add <username>")
		return nil
	}
	tw := tabwriter.NewWriter(cio.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "USERNAME\tSTATUS\tCREATED (UTC)\tLAST SIGN-IN (UTC)")
	for _, u := range users {
		status := "enabled"
		if u.Disabled {
			status = "disabled"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", u.Username, status, formatCLITime(u.CreatedAt), formatCLINullTime(u.LastLoginAt, "never"))
	}
	return tw.Flush()
}

func cliCreateToken(ctx context.Context, store authStore, cio cliIO, parsed cliArgs) error {
	if parsed.passwordStdin || len(parsed.positional) > 0 || !parsed.nameSet {
		return usageError(`token create needs --name, for example: avsm-api token create --name "Room scheduler"`)
	}
	name, err := validateTokenName(parsed.name)
	if err != nil {
		return usageError("%v", err)
	}
	token, digest, err := newAPIToken()
	if err != nil {
		return err
	}
	if err := store.CreateToken(ctx, name, digest); errors.Is(err, errDuplicate) {
		return failf("a token named %q already exists; revoke it first or choose another name", name)
	} else if err != nil {
		return err
	}
	fmt.Fprintf(cio.stderr, "Created API token %q. Copy it now: the server keeps only a hash, so it cannot be shown again.\n", name)
	fmt.Fprintln(cio.stdout, token)
	return nil
}

func cliRevokeToken(ctx context.Context, store authStore, cio cliIO, parsed cliArgs) error {
	if parsed.passwordStdin || parsed.nameSet || len(parsed.positional) != 1 {
		return usageError(`token revoke takes the token's name, for example: avsm-api token revoke "Room scheduler"`)
	}
	name := strings.TrimSpace(parsed.positional[0])
	found, err := store.RevokeToken(ctx, name)
	if err != nil {
		return err
	}
	if !found {
		return failf("there is no token named %q (see: avsm-api token list)", name)
	}
	fmt.Fprintf(cio.stdout, "Token %q revoked. Apps using it are refused within 30 seconds.\n", name)
	return nil
}

func cliListTokens(ctx context.Context, store authStore, cio cliIO, parsed cliArgs) error {
	if err := noExtraArgs(parsed); err != nil {
		return err
	}
	tokens, err := store.ListTokens(ctx)
	if err != nil {
		return err
	}
	if len(tokens) == 0 {
		fmt.Fprintln(cio.stdout, `No API tokens yet. Create one with: avsm-api token create --name "<app or person>"`)
		return nil
	}
	tw := tabwriter.NewWriter(cio.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tCREATED (UTC)\tLAST USED (UTC)")
	for _, t := range tokens {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", t.Name, formatCLITime(t.CreatedAt), formatCLINullTime(t.LastUsedAt, "never"))
	}
	return tw.Flush()
}
