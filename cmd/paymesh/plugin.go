package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/plugins"
)

// paymesh plugin check|hash|keygen|sign: out-of-process adapters (05 §5.6, docs/guides/plugins.md).
func cmdPlugin(ctx context.Context, args []string) error {
	return subcommand(ctx, "plugin", args, map[string]func(context.Context, []string) error{
		"check":  cmdPluginCheck,
		"hash":   cmdPluginHash,
		"keygen": cmdPluginKeygen,
		"sign":   cmdPluginSign,
	})
}

// cmdPluginCheck starts every plugin of a plugins file as `paymesh serve` would and checks what
// the registry checks: the handshake, the manifest, a code no built-in adapter uses, and
// capabilities that match the interfaces the plugin implements.
func cmdPluginCheck(ctx context.Context, args []string) error {
	fs := newFlags("plugin check", "[--file plugins.yaml] [--development]")
	file := fs.String("file", os.Getenv("PAYMESH_PLUGINS_FILE"), "plugins file (default $PAYMESH_PLUGINS_FILE)")
	dev := fs.Bool("development", false, "allow launched plugins that are neither pinned nor signed, as development mode does")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	if *file == "" {
		return &exitError{code: 2, msg: "name the plugins file with --file or PAYMESH_PLUGINS_FILE"}
	}
	cfg, err := plugins.LoadConfig(*file, !*dev)
	if err != nil {
		return &exitError{code: 1, msg: err.Error()}
	}
	builtin := []string{"sandbox"}
	for _, p := range all.Providers() {
		builtin = append(builtin, p.Code())
	}
	h, err := plugins.Start(ctx, cfg, plugins.Options{Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
		Dir: os.Getenv("PAYMESH_PLUGIN_DIR"), HealthInterval: time.Hour})
	if err != nil {
		return &exitError{code: 1, msg: err.Error()}
	}
	defer h.Close()
	status := map[string]plugins.Status{}
	for _, st := range h.Status() {
		status[st.Code] = st
	}
	failed := 0
	// A plugin with required: false that did not start is left out of the host (its error is
	// logged above): it fails the check all the same.
	for _, code := range cfg.Codes() {
		if _, started := status[code]; !started {
			stdout("%s\n  problem: the plugin did not start (see the error above)\n", code)
			failed++
		}
	}
	for _, p := range h.Providers() {
		st := status[p.Code()]
		stdout("%s %s (contract %s, %s)\n", p.Code(), p.Info().Version, p.Info().ContractVersion, p.Info().Maturity)
		stdout("  manifest sha256: %s\n", st.ManifestSHA256)
		if st.FileSHA256 != "" {
			stdout("  file sha256:     %s\n", st.FileSHA256)
		}
		stdout("  implements:      %s\n", strings.Join(append([]string{"Provider"}, st.Implements...), ", "))
		var problems []string
		if slices.Contains(builtin, p.Code()) {
			problems = append(problems, "the code is a built-in adapter's: PayMesh would refuse to start")
		}
		for _, env := range []sdk.Environment{sdk.EnvTest, sdk.EnvLive} {
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			caps, err := p.Capabilities(cctx, sdk.Connection{Environment: env, Settings: map[string]string{},
				Credentials: sdk.StaticCredentials{}, Clock: sdk.SystemClock{}})
			cancel()
			if err != nil {
				problems = append(problems, fmt.Sprintf("capabilities (%s): %v", env, err))
				continue
			}
			if err := sdk.CheckInterfaces(p, caps); err != nil {
				problems = append(problems, fmt.Sprintf("capabilities (%s): %v", env, err))
			}
		}
		if len(problems) == 0 {
			stdout("  ok\n")
			continue
		}
		failed++
		for _, pr := range problems {
			stdout("  problem: %s\n", pr)
		}
	}
	if failed > 0 {
		return &exitError{code: 1, msg: fmt.Sprintf("%d plugin(s) have problems", failed)}
	}
	return nil
}

func cmdPluginHash(_ context.Context, args []string) error {
	fs := newFlags("plugin hash", "<file>")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errUsage
	}
	sum, err := plugins.FileSHA256(fs.Arg(0))
	if err != nil {
		return &exitError{code: 1, msg: err.Error()}
	}
	stdout("%s\n", sum)
	return nil
}

func cmdPluginKeygen(_ context.Context, args []string) error {
	fs := newFlags("plugin keygen", "--out key.pem")
	out := fs.String("out", "", "file for the private signing key (created with mode 0600; never overwritten)")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	if *out == "" {
		fs.Usage()
		return errUsage
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return &exitError{code: 1, msg: err.Error()}
	}
	if err := pem.Encode(f, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	stdout("Private key written to %s: keep it offline, where plugins are built.\n", *out)
	stdout("Public key for trusted_keys in the plugins file:\n%s\n", base64.StdEncoding.EncodeToString(pub))
	return nil
}

func cmdPluginSign(_ context.Context, args []string) error {
	fs := newFlags("plugin sign", "--key key.pem [--out file.sig] <file>")
	keyFile := fs.String("key", "", "private signing key made by `paymesh plugin keygen`")
	out := fs.String("out", "", "write the signature here instead of printing it")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *keyFile == "" || fs.NArg() != 1 {
		fs.Usage()
		return errUsage
	}
	b, err := os.ReadFile(*keyFile)
	if err != nil {
		return &exitError{code: 1, msg: err.Error()}
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return &exitError{code: 1, msg: *keyFile + " is not a PEM key"}
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	priv, ok := k.(ed25519.PrivateKey)
	if err != nil || !ok {
		return &exitError{code: 1, msg: *keyFile + " is not an Ed25519 private key"}
	}
	sum, err := plugins.FileSHA256(fs.Arg(0))
	if err != nil {
		return &exitError{code: 1, msg: err.Error()}
	}
	sig := plugins.Sign(priv, sum)
	if *out == "" {
		stdout("%s\n", sig)
		return nil
	}
	if err := os.WriteFile(*out, []byte(sig+"\n"), 0o644); err != nil { //nolint:gosec // G306: a signature is public
		return &exitError{code: 1, msg: err.Error()}
	}
	stdout("Signature of %s (SHA-256 %s) written to %s\n", fs.Arg(0), sum, *out)
	return nil
}
