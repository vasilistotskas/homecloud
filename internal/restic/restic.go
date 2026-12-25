// Package restic drives the restic backup program through its documented CLI
// contract: exit codes and JSON output (restic docs, "Scripting", v0.20.0).
// The repository may live behind rclone (a repository "rclone:<remote>:<path>"),
// which restic starts itself.
package restic

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/platform"
	"github.com/vasilistotskas/homecloud/internal/tool"
)

// Exit codes restic documents ("Scripting", Exit codes). An unknown code is a
// failure, as the docs require.
const (
	exitSourceUnread  = 3
	exitNoRepository  = 10
	exitLocked        = 11
	exitWrongPassword = 12
	exitCancelled     = 130
)

// checkFoundDamage is how restic check ends when it found damage
// (cmd_check.go, errors.Fatal, at v0.20.0).
const checkFoundDamage = "repository contains errors"

// rclonePrefix starts a repository reached through rclone.
const rclonePrefix = "rclone:"

// Errors for the exit codes the agent acts on.
var (
	// ErrNoRepository: the repository does not exist (exit 10); create it
	// with "homecloud offsite init".
	ErrNoRepository = errors.New("the off-site repository does not exist")
	// ErrLocked: another restic process holds the repository (exit 11).
	ErrLocked = errors.New("the off-site repository is locked by another restic process")
	// ErrWrongPassword: the password does not open the repository (exit 12).
	ErrWrongPassword = errors.New("the off-site password does not open the repository")
	// ErrSourceUnread: backup made a snapshot but could not read some files (exit 3).
	ErrSourceUnread = errors.New("restic could not read some files")
	// ErrNotFound: dump found no such file in the snapshot.
	ErrNotFound = errors.New("not in the snapshot")
)

var (
	resticVersionPattern = regexp.MustCompile(`(?m)^restic (\d+\.\d+\.\d+) compiled with `)
	rcloneVersionPattern = regexp.MustCompile(`(?m)^rclone v(\d+\.\d+\.\d+)\s*$`)
)

// Pins returns the version pins of the configured restic and, for a
// repository behind rclone, rclone.
func Pins(cfg config.Offsite) []tool.Pin {
	pins := []tool.Pin{{
		Name: "restic", Binary: cfg.ResticBinary, Args: []string{"version"},
		Pattern: resticVersionPattern, Want: cfg.ResticVersion,
	}}
	if UsesRclone(cfg.Repository) {
		pins = append(pins, tool.Pin{
			Name: "rclone", Binary: cfg.RcloneBinary, Args: []string{"version"},
			Pattern: rcloneVersionPattern, Want: cfg.RcloneVersion,
		})
	}
	return pins
}

// UsesRclone reports whether repository is reached through rclone.
func UsesRclone(repository string) bool { return strings.HasPrefix(repository, rclonePrefix) }

// Files of the off-site copy in the per-user state directory
// (platform.StateDir), never in the archive or the configuration file.
const (
	// PasswordFile holds the repository's password.
	PasswordFile = "offsite-password"
	// RcloneConfigFile is rclone's configuration: its remotes and their tokens.
	RcloneConfigFile = "rclone.conf"
	// cacheDir is restic's local cache of repository metadata.
	cacheDir = "restic-cache"
)

// Configured is the repository [offsite] names, opened with the password and
// rclone configuration in the per-user state directory.
func Configured(cfg config.Offsite) (Repo, error) {
	state, err := platform.StateDir()
	if err != nil {
		return Repo{}, err
	}
	repo := Repo{
		Binary: cfg.ResticBinary, Rclone: cfg.RcloneBinary, Repository: cfg.Repository,
		PasswordFile: filepath.Join(state, PasswordFile),
		CacheDir:     filepath.Join(state, cacheDir),
	}
	if UsesRclone(cfg.Repository) {
		repo.RcloneConfig = filepath.Join(state, RcloneConfigFile)
	}
	return repo, nil
}

// NewPassword saves a new random password (256 bits, base64url) at path,
// owner-only, unless a file is there already, and reports whether it did.
func NewPassword(path string) (bool, error) {
	switch _, err := os.Stat(path); {
	case err == nil:
		return false, nil
	case !errors.Is(err, fs.ErrNotExist):
		return false, fmt.Errorf("read the off-site password file: %w", err)
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return false, fmt.Errorf("generate the off-site password: %w", err)
	}
	if err := platform.WriteSecretFile(path, []byte(base64.RawURLEncoding.EncodeToString(key[:])+"\n")); err != nil {
		return false, err
	}
	return true, nil
}

// Repo is one restic repository and how to open it.
type Repo struct {
	// Binary is restic; Rclone is rclone, for a repository behind it.
	Binary, Rclone string
	Repository     string
	// PasswordFile holds the repository password; RcloneConfig is rclone's
	// configuration (its remotes and their tokens). Both are secrets.
	PasswordFile, RcloneConfig string
	// CacheDir is restic's local cache of repository metadata.
	CacheDir string
}

// args are the global options every command takes.
func (r Repo) args(cmd ...string) []string {
	a := []string{"--repo", r.Repository, "--password-file", r.PasswordFile, "--cache-dir", r.CacheDir}
	if UsesRclone(r.Repository) {
		// restic splits rclone.program like a shell and treats a backslash as
		// an escape, so a Windows path must use forward slashes.
		a = append(a, "-o", "rclone.program="+filepath.ToSlash(r.Rclone))
	}
	return append(a, cmd...)
}

func (r Repo) command(ctx context.Context, env []string, cmd ...string) *exec.Cmd {
	c := platform.Command(ctx, r.Binary, r.args(cmd...)...)
	c.Env = append(os.Environ(), env...)
	if r.RcloneConfig != "" {
		c.Env = append(c.Env, "RCLONE_CONFIG="+r.RcloneConfig)
	}
	return c
}

// exitError is restic's final JSON message on stderr when a command fails
// ("Exit errors"): its code and message.
type exitError struct {
	MessageType string `json:"message_type"`
	Code        int    `json:"code"`
	Message     string `json:"message"`
}

// stderrLog keeps restic's JSON error messages from stderr: the exit error,
// and a bounded list of the others ("error" lines of backup and check).
type stderrLog struct {
	exit    *exitError
	errors  []string
	dropped int
	tail    tool.Tail
	partial []byte
}

// maxErrors bounds the error messages kept from one command.
const maxErrors = 20

func (l *stderrLog) Write(p []byte) (int, error) {
	_, _ = l.tail.Write(p) // Tail never fails
	l.partial = append(l.partial, p...)
	for {
		i := bytes.IndexByte(l.partial, '\n')
		if i < 0 {
			break
		}
		l.line(l.partial[:i])
		l.partial = l.partial[i+1:]
	}
	return len(p), nil
}

func (l *stderrLog) line(b []byte) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return
	}
	var m struct {
		MessageType string `json:"message_type"`
		Code        int    `json:"code"`
		Message     string `json:"message"`
		Error       struct {
			Message string `json:"message"`
		} `json:"error"`
		During string `json:"during"`
		Item   string `json:"item"`
	}
	if json.Unmarshal(b, &m) != nil {
		return
	}
	switch m.MessageType {
	case "exit_error":
		l.exit = &exitError{MessageType: m.MessageType, Code: m.Code, Message: m.Message}
	case "error":
		msg := m.Message
		if m.Error.Message != "" {
			msg = m.Error.Message
		}
		if m.Item != "" {
			msg = m.Item + ": " + msg
		}
		if len(l.errors) < maxErrors {
			l.errors = append(l.errors, strings.TrimSpace(msg))
		} else {
			l.dropped++
		}
	}
}

func (l *stderrLog) close() {
	if len(l.partial) > 0 {
		l.line(l.partial)
		l.partial = nil
	}
}

// Errors are the error messages restic printed, at most maxErrors, and how
// many more there were.
func (l *stderrLog) Errors() ([]string, int) { return l.errors, l.dropped }

// run runs a command whose stdout goes to out, and maps its exit.
func (r Repo) run(ctx context.Context, out io.Writer, cmd ...string) (*stderrLog, error) {
	return r.runEnv(ctx, out, nil, cmd...)
}

// runEnv is run with environment variables added for restic.
func (r Repo) runEnv(ctx context.Context, out io.Writer, env []string, cmd ...string) (*stderrLog, error) {
	c := r.command(ctx, env, cmd...)
	log := &stderrLog{}
	c.Stdout, c.Stderr = out, log
	err := c.Run()
	log.close()
	return log, r.mapExit(ctx, cmd[0], err, log)
}

// mapExit turns a command's end into nil, a documented error, or a failure
// carrying restic's message.
func (r Repo) mapExit(ctx context.Context, name string, err error, log *stderrLog) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("restic %s: %w", name, ctx.Err())
	}
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return fmt.Errorf("restic %s: %w", name, err)
	}
	msg := log.tail.String()
	if log.exit != nil {
		msg = strings.TrimSpace(log.exit.Message)
	}
	switch code := exitErr.ExitCode(); code {
	case exitNoRepository:
		return fmt.Errorf("restic %s: %w", name, ErrNoRepository)
	case exitLocked:
		return fmt.Errorf("restic %s: %w: %s", name, ErrLocked, msg)
	case exitWrongPassword:
		return fmt.Errorf("restic %s: %w", name, ErrWrongPassword)
	case exitSourceUnread:
		return fmt.Errorf("restic %s: %w", name, ErrSourceUnread)
	case exitCancelled:
		return fmt.Errorf("restic %s was cancelled", name)
	default:
		return fmt.Errorf("restic %s failed with exit code %d: %s", name, code, msg)
	}
}

// Exists reports whether the repository exists ("cat config", the check the
// docs suggest): false on exit 10, an error for anything but success.
func (r Repo) Exists(ctx context.Context) (bool, error) {
	_, err := r.run(ctx, io.Discard, "cat", "config", "--json")
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, ErrNoRepository):
		return false, nil
	default:
		return false, err
	}
}

// Init creates the repository.
func (r Repo) Init(ctx context.Context) error {
	_, err := r.run(ctx, io.Discard, "init", "--json")
	return err
}

// unlockTimeout bounds Unlock, which lists and removes a few small files:
// seconds, also behind rclone. One that takes this long hangs.
const unlockTimeout = 10 * time.Minute

// Unlock removes stale locks only: those of a restic process that ended
// without removing its own (killed, or the computer went down) and those not
// refreshed for 30 minutes. A live process's lock stays.
func (r Repo) Unlock(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, unlockTimeout)
	defer cancel()
	_, err := r.run(ctx, io.Discard, "unlock", "--json")
	return err
}

// BackupSummary is backup's final "summary" message ("Scripting", backup).
type BackupSummary struct {
	FilesNew            uint64  `json:"files_new"`
	FilesChanged        uint64  `json:"files_changed"`
	FilesUnmodified     uint64  `json:"files_unmodified"`
	DataAdded           uint64  `json:"data_added"`
	DataAddedPacked     uint64  `json:"data_added_packed"`
	TotalFilesProcessed uint64  `json:"total_files_processed"`
	TotalBytesProcessed uint64  `json:"total_bytes_processed"`
	TotalDuration       float64 `json:"total_duration"`
	// SnapshotID is empty when no snapshot was made: a failed backup.
	SnapshotID string `json:"snapshot_id"`
}

// BackupProgress is backup's latest "status" message: how far it got.
type BackupProgress struct {
	PercentDone float64 `json:"percent_done"`
	FilesDone   uint64  `json:"files_done"`
	TotalFiles  uint64  `json:"total_files"`
	BytesDone   uint64  `json:"bytes_done"`
	TotalBytes  uint64  `json:"total_bytes"`
}

// BackupResult is what a backup reported: its summary when it made a
// snapshot, its latest progress (also when it was stopped), and the errors
// about files it could not read.
type BackupResult struct {
	Summary  BackupSummary
	Progress BackupProgress
	Errors   []string
}

// progressFPS is how often backup reports its progress: once a minute
// (RESTIC_PROGRESS_FPS, "Scripting", JSON output), so a run stopped at its
// time limit still says how far it got without a line ten times a second.
const progressFPS = "0.0166"

// Backup saves paths in a new snapshot tagged tag, leaving out what matches
// excludes. A snapshot made although some files could not be read returns
// its summary with an ErrSourceUnread-wrapping error.
func (r Repo) Backup(ctx context.Context, tag string, paths, excludes []string) (BackupResult, error) {
	cmd := []string{"backup", "--json", "--tag", tag}
	for _, e := range excludes {
		cmd = append(cmd, "--exclude", e)
	}
	cmd = append(cmd, "--")
	cmd = append(cmd, paths...)
	var res BackupResult
	found := false
	out := lineWriter(func(b []byte) {
		var m struct {
			MessageType string `json:"message_type"`
		}
		if json.Unmarshal(b, &m) != nil {
			return
		}
		switch m.MessageType {
		case "summary":
			found = json.Unmarshal(b, &res.Summary) == nil
		case "status":
			var p BackupProgress
			if json.Unmarshal(b, &p) == nil {
				res.Progress = p
			}
		}
	})
	log, err := r.runEnv(ctx, out, []string{"RESTIC_PROGRESS_FPS=" + progressFPS}, cmd...)
	out.flush()
	errs, dropped := log.Errors()
	if dropped > 0 {
		errs = append(errs, fmt.Sprintf("… and %d more", dropped))
	}
	res.Errors = errs
	if err != nil && !errors.Is(err, ErrSourceUnread) {
		res.Summary = BackupSummary{}
		return res, err
	}
	if !found || res.Summary.SnapshotID == "" {
		// The docs: snapshot_id "is omitted if snapshot creation was skipped".
		res.Summary = BackupSummary{}
		return res, errors.Join(err, errors.New("restic backup made no snapshot"))
	}
	return res, err
}

// CheckSummary is check's final "summary" message ("Scripting", check).
type CheckSummary struct {
	NumErrors          int64    `json:"num_errors"`
	BrokenPacks        []string `json:"broken_packs"`
	SuggestRepairIndex bool     `json:"suggest_repair_index"`
	SuggestPrune       bool     `json:"suggest_prune"`
}

// Check checks the repository's structure and reads back the part subset of
// its data ("n/t": the n-th of t parts), so t runs with n = 1…t read all of
// it. Damage found is reported in the summary and the messages, with a nil
// error; an error means the check could not run.
func (r Repo) Check(ctx context.Context, subset string) (CheckSummary, []string, error) {
	var sum CheckSummary
	found := false
	out := lineWriter(func(b []byte) {
		var m struct {
			MessageType string `json:"message_type"`
		}
		if json.Unmarshal(b, &m) == nil && m.MessageType == "summary" && json.Unmarshal(b, &sum) == nil {
			found = true
		}
	})
	log, err := r.run(ctx, out, "check", "--json", "--read-data-subset", subset)
	out.flush()
	errs, dropped := log.Errors()
	if dropped > 0 {
		errs = append(errs, fmt.Sprintf("… and %d more", dropped))
	}
	// check ends with "repository contains errors" (exit 1) when it found
	// damage, and the summary says what. Any other failure also sets
	// num_errors (to 1, cmd_check.go at v0.20.0), so only that end counts as
	// findings; everything else is an error.
	if found && log.exit != nil && log.exit.Code == 1 && strings.Contains(log.exit.Message, checkFoundDamage) {
		return sum, errs, nil
	}
	if err != nil {
		return CheckSummary{}, errs, err
	}
	if !found {
		return CheckSummary{}, errs, errors.New("restic check wrote no summary")
	}
	return sum, errs, nil
}

// Dump writes the file at path (as the snapshot names it, see
// platform.SnapshotPath) in snapshot to w. A path the snapshot does not hold
// is ErrNotFound.
func (r Repo) Dump(ctx context.Context, snapshot, path string, w io.Writer) error {
	log, err := r.run(ctx, w, "dump", "--", snapshot, path)
	if err == nil {
		return nil
	}
	// restic reports a missing path with exit 1 and "path … not found in
	// snapshot" (cmd_dump.go, v0.20.0); its JSON output is not used for dump.
	if strings.Contains(log.tail.String(), "not found in snapshot") {
		return fmt.Errorf("%s: %w", path, ErrNotFound)
	}
	return err
}

// lineFunc calls fn with each complete line written to it.
type lineFunc struct {
	fn  func([]byte)
	buf []byte
}

func lineWriter(fn func([]byte)) *lineFunc { return &lineFunc{fn: fn} }

func (l *lineFunc) Write(p []byte) (int, error) {
	l.buf = append(l.buf, p...)
	consumed := 0
	for {
		i := bytes.IndexByte(l.buf[consumed:], '\n')
		if i < 0 {
			break
		}
		l.fn(bytes.TrimSpace(l.buf[consumed : consumed+i]))
		consumed += i + 1
	}
	l.buf = append(l.buf[:0], l.buf[consumed:]...)
	return len(p), nil
}

func (l *lineFunc) flush() {
	if len(bytes.TrimSpace(l.buf)) > 0 {
		l.fn(bytes.TrimSpace(l.buf))
	}
	l.buf = nil
}
