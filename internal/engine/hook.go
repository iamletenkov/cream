package engine

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/iamletenkov/cream/internal/cerr"
	"github.com/iamletenkov/cream/internal/config"
	"github.com/iamletenkov/cream/internal/fsx"
	"github.com/iamletenkov/cream/internal/keytype"
	"github.com/iamletenkov/cream/internal/manifest"
	"github.com/iamletenkov/cream/internal/runner"
)

// RunHook runs hook of an installed extension (spec §6.1–§6.3) and waits.
//
// env carries what only the caller knows (Phase, PrevVersion, Reason,
// ChangedKeys, Build — scope: build values, secret ones masked in output);
// RunHook fills Ext, ExtVersion, the directories, Root and the
// non-secret domain values, and defaults Phase to e.Phase(). The lock/<ext>
// the caller holds is passed to the hook when ctx comes from WithLock.
// Output of the hook goes to e.Stderr with known secret values masked.
//
// Outcomes: OK — nil error; Reboot — nil error, /run/reboot-required is
// created in the live phase and an existing registry record gets
// reboot_required; NotApplicable — 68 hook.not_applicable (a caller with
// --allow-skip ignores it, configure always does: status skipped, §10.8);
// Failed — 79 hook.failed, details.hook_exit and
// details.timed_out. A hook the manifest does not declare is a bug of the
// caller (70).
func (e *Engine) RunHook(ctx context.Context, in Installed, hook manifest.HookName, env runner.EnvInput) (runner.Outcome, error) {
	name := in.Record.Name
	if in.Manifest == nil {
		return runner.Failed, cerr.New(cerr.ExitInternal, cerr.CodeInternal, "%s: хук %s без манифеста", name, hook)
	}
	if name == "" {
		name = in.Manifest.Name
	}
	decl, ok := in.Manifest.Hooks[hook]
	if !ok {
		return runner.Failed, cerr.New(cerr.ExitInternal, cerr.CodeInternal, "%s: хук %s не объявлен в манифесте", name, hook)
	}
	dom := config.Open(e.L, name, in.Manifest.Config)
	values, err := dom.Values()
	if err != nil {
		return runner.Failed, err
	}
	secrets, err := dom.Secrets()
	if err != nil {
		return runner.Failed, err
	}
	// scope: build values the caller passes (install/upgrade) are masked like
	// the domain's secrets when the key is a secret (§10.9).
	for k, v := range env.Build {
		if sp, ok := in.Manifest.Config.Lookup(k); ok && sp.Secret != keytype.SecretNone && v != "" {
			secrets = append(secrets, v)
		}
	}
	// The key of the extension's source (ADR 0006, Р6) is masked like a secret.
	if env.SourceToken != "" {
		secrets = append(secrets, env.SourceToken)
	}
	if err := os.MkdirAll(e.L.StateDir(name), 0o755); err != nil {
		return runner.Failed, cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "%s: каталог состояния", name)
	}

	if env.Phase == "" {
		env.Phase = e.Phase()
	}
	env.Ext = name
	env.ExtVersion = in.Record.Version
	if env.ExtVersion == "" {
		env.ExtVersion = in.Manifest.Version.String()
	}
	env.ExtDir = e.L.ExtTree(name)
	env.EtcDir = e.L.EtcDir(name)
	env.StateDir = e.L.StateDir(name)
	env.Root = e.root()
	env.ConfigFile = e.L.ConfigFile(name)
	env.SecretsFile = e.L.SecretsFile(name)
	env.Values = values
	env.LockFD, env.LockMode = 0, ""
	spec := runner.Spec{
		Path:    filepath.Join(e.L.ExtTree(name), "hooks", string(hook)),
		Dir:     e.L.ExtTree(name),
		Stdout:  e.stderr(),
		Stderr:  e.stderr(),
		Timeout: decl.Timeout,
		Secrets: secrets,
	}
	if hl, ok := lockFrom(ctx); ok {
		spec.ExtraFiles = []*os.File{hl.h.File()}
		env.LockFD = runner.FirstExtraFD
		env.LockMode = hl.m.String()
	}
	if err := e.familyEnv(&env); err != nil {
		return runner.Failed, err
	}
	spec.Env = runner.BuildEnv(env)

	res, err := e.Run.Run(ctx, spec)
	if err != nil {
		if ctx.Err() != nil {
			return runner.Failed, cerr.Wrap(err, cerr.ExitHook, "hook.failed", "%s: хук %s прерван", name, hook)
		}
		ce := cerr.Wrap(err, cerr.ExitHook, "hook.failed", "%s: хук %s не запустился", name, hook)
		ce.Details = map[string]any{"hook": string(hook), "hook_exit": res.ExitCode, "timed_out": false}
		return runner.Failed, ce
	}
	if res.TimedOut {
		ce := cerr.New(cerr.ExitHook, "hook.failed", "%s: хук %s не завершился за %s", name, hook, decl.Timeout)
		ce.Details = map[string]any{"hook": string(hook), "hook_exit": res.ExitCode, "timed_out": true}
		return runner.Failed, ce
	}
	out := runner.Classify(res.ExitCode)
	switch out {
	case runner.OK:
		return out, nil
	case runner.Reboot:
		return out, e.markReboot(name, env.Phase)
	case runner.NotApplicable:
		ce := cerr.New(cerr.ExitNotApplicable, "hook.not_applicable",
			"%s: хук %s сообщил, что расширение неприменимо в этой среде (код 20)", name, hook)
		ce.Details = map[string]any{"hook": string(hook), "hook_exit": res.ExitCode}
		return out, ce
	default:
		ce := cerr.New(cerr.ExitHook, "hook.failed", "%s: хук %s завершился с кодом %d", name, hook, res.ExitCode)
		ce.Details = map[string]any{"hook": string(hook), "hook_exit": res.ExitCode, "timed_out": false}
		return out, ce
	}
}

// familyEnv adds what the OpenWrt layout gives hooks and actions (ADR-0005):
// TMPDIR on disk (/tmp is RAM there) and, in the build phase, IPKG_INSTROOT=/
// with APK_CONFIG — package scripts enable services without starting them,
// as policy-rc.d does on Debian. apk 3 runs package scripts with a clean
// environment unless preserve-env is set, so cream hands apk a copy of the
// image's /etc/apk/config with preserve-env added. TMPDIR is left out when
// its directory cannot be prepared (cream run without root); system init
// creates it. On the Debian layout it does nothing.
func (e *Engine) familyEnv(env *runner.EnvInput) error {
	if !e.L.OpenWrt() {
		return nil
	}
	dir := e.L.HookTmp()
	if prepareTmp(dir) {
		env.TmpDir = dir
	}
	if env.Phase != PhaseBuild {
		return nil
	}
	conf, err := e.apkBuildConfig()
	if err != nil {
		return err
	}
	env.InstRoot, env.ApkConfig = "/", conf
	return nil
}

// prepareTmp makes dir a sticky 1777 directory, touching its mode only when
// it differs; false — it cannot be used.
func prepareTmp(dir string) bool {
	const mode = os.ModeDir | os.ModeSticky | 0o777
	if st, err := os.Stat(dir); err == nil && st.Mode() == mode {
		return true
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	return os.Chmod(dir, os.ModeSticky|0o777) == nil
}

// maxApkConfig bounds what is read from the image's /etc/apk/config.
const maxApkConfig = 64 << 10

// readInRoot reads rel under root through os.OpenInRoot: a symlink of a
// foreign --root tree does not lead to a file of the host.
func readInRoot(root, rel string, limit int64) ([]byte, error) {
	f, err := os.OpenInRoot(root, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, limit))
}

// apkBuildConfig writes the apk configuration of the build phase: the
// image's own /etc/apk/config (if any) and preserve-env.
func (e *Engine) apkBuildConfig() (string, error) {
	p := e.L.ApkBuildConfig()
	own, err := readInRoot(e.root(), "etc/apk/config", maxApkConfig)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", cerr.Wrap(err, cerr.ExitState, cerr.CodeIORead, "/etc/apk/config")
	}
	own = append(own, []byte("\n# cream, build phase (ADR-0005): package scripts see IPKG_INSTROOT\npreserve-env\n")...)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "%s", p)
	}
	if err := fsx.WriteAtomic(p, own, 0o644); err != nil {
		return "", cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "%s", p)
	}
	return p, nil
}

// root is CREAM_ROOT of hooks: the layout root, "/" for the real one.
func (e *Engine) root() string {
	if e.L.Root == "" {
		return "/"
	}
	return e.L.Root
}

// markReboot records that a hook asked for a reboot (§6.2): the registry
// record, when there is one, and /run/reboot-required on a live machine.
func (e *Engine) markReboot(ext, phase string) error {
	rec, ok, err := e.Store.Get(ext)
	if err != nil {
		return err
	}
	if ok && !rec.RebootRequired {
		rec.RebootRequired = true
		if err := e.Store.Put(*rec); err != nil {
			return err
		}
	}
	if phase != PhaseLive {
		return nil
	}
	p := e.L.RebootRequired()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "%s", p)
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "%s", p)
	}
	if err := f.Close(); err != nil {
		return cerr.Wrap(err, cerr.ExitState, cerr.CodeIOWrite, "%s", p)
	}
	return nil
}
