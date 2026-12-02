package source

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"

	"github.com/iamletenkov/cream/internal/cerr"
	"github.com/iamletenkov/cream/internal/fsx"
)

// MaxKeySize bounds a source key: the --auth-file file and --auth-stdin.
const MaxKeySize = 4 << 10

// maxAuthFile bounds auth.d/<name>.yaml.
const maxAuthFile = 16 << 10

// Auth is what a source has beyond sources.yaml (ADR 0006, Р12): the base of
// its distribution and its key. It lives in auth.d/<name>.yaml next to
// sources.yaml — root, 0600, in a 0700 directory — so sources.yaml keeps the
// schema of cream 1.5 and a cream rolled back to 1.5 still reads it.
//
// The key is AuthFile (a path; the file is read on every use, Key) or Token
// (the value of --auth-stdin), never both. It is sent only as
// `Authorization: Bearer` to the https host of the request (Р5, Р13).
type Auth struct {
	Dist     string `yaml:"dist,omitempty"`
	AuthFile string `yaml:"auth_file,omitempty"`
	Token    string `yaml:"token,omitempty"`
}

// KeyFunc returns the key for a request ("" — none). The fetcher calls it
// only when an https request is about to go out (Р13).
type KeyFunc func() (string, error)

// AuthDir is the directory auth.d next to sourcesFile.
func AuthDir(sourcesFile string) string { return filepath.Join(filepath.Dir(sourcesFile), "auth.d") }

// AuthPath is auth.d/<name>.yaml next to sourcesFile.
func AuthPath(sourcesFile, name string) string {
	return filepath.Join(AuthDir(sourcesFile), name+".yaml")
}

// IsZero reports an Auth with neither base nor key.
func (a Auth) IsZero() bool { return a == Auth{} }

// Kind is what `source show/list` print instead of the key (Р4):
// "file:<path>", "stored" or "" (no key).
func (a Auth) Kind() string {
	switch {
	case a.AuthFile != "":
		return "file:" + a.AuthFile
	case a.Token != "":
		return "stored"
	}
	return ""
}

// Key returns the key: the stored value, or the content of AuthFile read
// now (a regular file of one line, at most MaxKeySize bytes, trimmed). A
// missing file is 69 source.auth_missing with the path; a bad file is 65
// source.auth_invalid. Neither error carries the value.
func (a Auth) Key() (string, error) {
	switch {
	case a.Token != "":
		return a.Token, nil
	case a.AuthFile == "":
		return "", nil
	}
	return readKeyFile(a.AuthFile)
}

func readKeyFile(path string) (string, error) {
	// O_NONBLOCK: a FIFO must not block the open; it is refused below.
	fd, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		e := cerr.New(cerr.ExitSource, "source.auth_missing", "нет файла ключа %s", path)
		e.Details = map[string]any{"auth_file": path}
		return "", e
	}
	if err != nil {
		return "", cerr.Wrap(err, cerr.ExitState, cerr.CodeIORead, "файл ключа %s", path)
	}
	defer func() { _ = fd.Close() }()
	st, err := fd.Stat()
	if err != nil {
		return "", cerr.Wrap(err, cerr.ExitState, cerr.CodeIORead, "файл ключа %s", path)
	}
	if !st.Mode().IsRegular() {
		return "", keyInvalid("файл ключа %s: не обычный файл", path)
	}
	data, err := io.ReadAll(io.LimitReader(fd, MaxKeySize+1))
	if err != nil {
		return "", cerr.Wrap(err, cerr.ExitState, cerr.CodeIORead, "файл ключа %s", path)
	}
	k, err := ParseKey(data)
	if err != nil {
		return "", keyInvalid("файл ключа %s: %v", path, err)
	}
	return k, nil
}

// ParseKey checks a key read from a file or stdin: at most MaxKeySize bytes,
// one line, spaces around trimmed, only visible ASCII (it goes into an HTTP
// header and a hook's environment). Errors (65 source.auth_invalid) never
// carry the value.
func ParseKey(data []byte) (string, error) {
	if len(data) > MaxKeySize {
		return "", keyInvalid("ключ больше %d байт", MaxKeySize)
	}
	k := strings.TrimSpace(string(data))
	if k == "" {
		return "", keyInvalid("ключ пуст")
	}
	if strings.ContainsAny(k, "\r\n") {
		return "", keyInvalid("ключ — больше одной строки")
	}
	if !visibleASCII(k) {
		return "", keyInvalid("ключ: допустимы только видимые знаки ASCII")
	}
	return k, nil
}

func visibleASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func keyInvalid(format string, a ...any) error {
	return cerr.New(cerr.ExitData, "source.auth_invalid", format, a...)
}

// CheckDist validates the base of a distribution (--dist, Р5): https with a
// host, without credentials, query or fragment. The trailing "/" is trimmed.
// The error never shows credentials.
func CheckDist(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("база раздачи: не разобран url")
	}
	switch {
	case u.Scheme != "https":
		return "", fmt.Errorf("база раздачи %s: нужен https://", u.Redacted())
	case u.User != nil:
		return "", errors.New("база раздачи: учётные данные в url не принимаются (ключ — --auth-file или --auth-stdin)")
	case u.Host == "":
		return "", fmt.Errorf("база раздачи %s: нет хоста", u.Redacted())
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return "", fmt.Errorf("база раздачи %s: без запроса и фрагмента", u.Redacted())
	}
	return strings.TrimRight(raw, "/"), nil
}

// checkAuth validates the fields of a (auth.d or flags).
func checkAuth(a Auth) error {
	if a.Dist != "" {
		if _, err := CheckDist(a.Dist); err != nil {
			return err
		}
	}
	switch {
	case a.AuthFile != "" && a.Token != "":
		return errors.New("auth_file и token несовместимы")
	case a.AuthFile != "" && !filepath.IsAbs(a.AuthFile):
		return errors.New("auth_file: нужен абсолютный путь")
	case a.Token != "":
		if k, err := ParseKey([]byte(a.Token)); err != nil || k != a.Token {
			return errors.New("token: неверный ключ")
		}
	}
	return nil
}

// LoadAuth reads auth.d/<name>.yaml next to sourcesFile; a missing file is
// the zero Auth. Permissions wider than 0600 or a link are 77 perm.auth;
// with checkPerm (root on the real root) the file is opened through
// fsx.OpenTrusted (owned by root, so is every directory on the path). An
// invalid file is 65 source.auth_invalid, without its content in the text.
func LoadAuth(sourcesFile, name string, checkPerm bool) (Auth, error) {
	if !nameRE.MatchString(name) {
		return Auth{}, cerr.New(cerr.ExitUsage, "usage.source", "имя источника %q", name)
	}
	p := AuthPath(sourcesFile, name)
	var (
		fd  *os.File
		err error
	)
	if checkPerm {
		fd, err = fsx.OpenTrusted(p, 0, 0o600)
	} else {
		fd, err = os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if errors.Is(err, syscall.ELOOP) {
			err = fmt.Errorf("%s: ссылка: %w", p, fsx.ErrUnsafePerm)
		}
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Auth{}, nil
	case errors.Is(err, fsx.ErrUnsafePerm):
		return Auth{}, cerr.Wrap(err, cerr.ExitPerm, "perm.auth", "ключ источника %s", name)
	case err != nil:
		return Auth{}, cerr.Wrap(err, cerr.ExitState, cerr.CodeIORead, "ключ источника %s", name)
	}
	defer func() { _ = fd.Close() }()
	st, err := fd.Stat()
	if err != nil {
		return Auth{}, cerr.Wrap(err, cerr.ExitState, cerr.CodeIORead, "ключ источника %s", name)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&^0o600 != 0 {
		return Auth{}, cerr.New(cerr.ExitPerm, "perm.auth", "ключ источника %s: %s — нужен обычный файл с правами 0600, сейчас %s",
			name, p, st.Mode())
	}
	data, err := io.ReadAll(io.LimitReader(fd, maxAuthFile+1))
	if err != nil {
		return Auth{}, cerr.Wrap(err, cerr.ExitState, cerr.CodeIORead, "ключ источника %s", name)
	}
	invalid := func(why string) error {
		return cerr.New(cerr.ExitData, "source.auth_invalid", "ключ источника %s: %s: %s", name, p, why)
	}
	if len(data) > maxAuthFile {
		return Auth{}, invalid(fmt.Sprintf("файл больше %d байт", maxAuthFile))
	}
	var a Auth
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	// The decoder's text may quote a value: only the expected shape is shown.
	if err := dec.Decode(&a); err != nil && !errors.Is(err, io.EOF) {
		return Auth{}, invalid("нужны поля dist, auth_file или token")
	}
	if err := checkAuth(a); err != nil {
		return Auth{}, invalid(err.Error())
	}
	return a, nil
}

// SaveAuth writes a to auth.d/<name>.yaml next to sourcesFile atomically
// with mode 0600; the directory auth.d is created (or narrowed) to 0700. A
// zero a removes the file.
func SaveAuth(sourcesFile, name string, a Auth) error {
	if a.IsZero() {
		return RemoveAuth(sourcesFile, name)
	}
	if !nameRE.MatchString(name) {
		return cerr.New(cerr.ExitUsage, "usage.source", "имя источника %q", name)
	}
	if err := checkAuth(a); err != nil {
		return cerr.New(cerr.ExitData, "source.auth_invalid", "ключ источника %s: %v", name, err)
	}
	dir := AuthDir(sourcesFile)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "каталог %s", filepath.Dir(dir))
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "каталог %s", dir)
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "каталог %s", dir)
	}
	if !st.IsDir() {
		return cerr.New(cerr.ExitPerm, "perm.auth", "%s: не каталог (ссылка?)", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "каталог %s", dir)
	}
	data, err := yaml.Marshal(a)
	if err != nil {
		return cerr.Wrap(err, cerr.ExitInternal, cerr.CodeInternal, "ключ источника %s", name)
	}
	if err := fsx.WriteAtomic(AuthPath(sourcesFile, name), data, 0o600); err != nil {
		return cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "ключ источника %s", name)
	}
	return nil
}

// RemoveAuth deletes auth.d/<name>.yaml; nothing to delete is not an error.
func RemoveAuth(sourcesFile, name string) error {
	if !nameRE.MatchString(name) {
		return cerr.New(cerr.ExitUsage, "usage.source", "имя источника %q", name)
	}
	p := AuthPath(sourcesFile, name)
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "ключ источника %s", name)
	}
	return nil
}
