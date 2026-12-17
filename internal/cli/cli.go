package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

const defaultServerURL = "http://localhost:8080"

// IO wires standard streams and environment lookup into the CLI seam.
type IO struct {
	In     io.Reader
	Out    io.Writer
	Err    io.Writer
	Getenv func(string) string
}

type globalOptions struct {
	serverURL       string
	serverSetByFlag bool
	token           string
	tokenSetByFlag  bool
	configPath      string
	jsonOut         bool
}

type usageError struct {
	msg string
}

func (e *usageError) Error() string { return e.msg }

// Run executes artifact-cli with the given arguments and returns a process exit code.
func Run(ctx context.Context, args []string, ioCfg IO) int {
	if ioCfg.In == nil {
		ioCfg.In = strings.NewReader("")
	}
	if ioCfg.Out == nil {
		ioCfg.Out = io.Discard
	}
	if ioCfg.Err == nil {
		ioCfg.Err = io.Discard
	}
	if ioCfg.Getenv == nil {
		ioCfg.Getenv = os.Getenv
	}

	opts := globalOptions{
		jsonOut: detectJSONFlag(args),
	}

	topFS := flag.NewFlagSet("artifact-cli", flag.ContinueOnError)
	topFS.SetOutput(io.Discard)
	registerGlobalFlags(topFS, &opts)

	var helpFlag bool
	topFS.BoolVar(&helpFlag, "h", false, "show help")
	topFS.BoolVar(&helpFlag, "help", false, "show help")

	if err := topFS.Parse(args); err != nil {
		writeCommandError(ioCfg.Err, opts.jsonOut, &usageError{msg: err.Error()})
		return 2
	}
	recordGlobalFlagVisits(topFS, &opts)

	rest := topFS.Args()
	if helpFlag || len(rest) == 0 {
		printRootUsage(ioCfg.Out)
		if len(rest) == 0 && !helpFlag {
			return 2
		}
		return 0
	}

	subcmd := strings.ToLower(strings.TrimSpace(rest[0]))
	subArgs := rest[1:]

	if subcmd == "help" {
		printRootUsage(ioCfg.Out)
		return 0
	}

	var err error
	switch subcmd {
	case "login":
		err = runLogin(ctx, subArgs, &opts, ioCfg)
	case "logout":
		err = runLogout(ctx, subArgs, &opts, ioCfg)
	case "whoami":
		err = runWhoAmI(ctx, subArgs, &opts, ioCfg)
	case "create":
		err = runCreate(ctx, subArgs, &opts, ioCfg)
	case "deploy":
		err = runDeploy(ctx, subArgs, &opts, ioCfg)
	case "logs":
		err = runLogs(ctx, subArgs, &opts, ioCfg)
	case "rollback":
		err = runRollback(ctx, subArgs, &opts, ioCfg)
	case "fork":
		err = runFork(ctx, subArgs, &opts, ioCfg)
	case "list":
		err = runList(ctx, subArgs, &opts, ioCfg)
	case "inspect":
		err = runInspect(ctx, subArgs, &opts, ioCfg)
	case "call":
		err = runCall(ctx, subArgs, &opts, ioCfg)
	default:
		err = &usageError{msg: fmt.Sprintf("unknown command %q (run 'artifact-cli --help' for usage)", subcmd)}
	}

	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		writeCommandError(ioCfg.Err, opts.jsonOut, err)
		var uErr *usageError
		if errors.As(err, &uErr) {
			return 2
		}
		return 1
	}
	return 0
}

func registerGlobalFlags(fs *flag.FlagSet, opts *globalOptions) {
	fs.StringVar(&opts.serverURL, "server", opts.serverURL, "Artifact server base URL (env: ARTIFACT_SERVER_URL, ARTIFACT_SERVER)")
	fs.StringVar(&opts.token, "token", opts.token, "Bearer auth token (env: ARTIFACT_TOKEN)")
	fs.StringVar(&opts.configPath, "config", opts.configPath, "path to local config file (env: ARTIFACT_CONFIG)")
	fs.BoolVar(&opts.jsonOut, "json", opts.jsonOut, "emit structured JSON output")
}

func recordGlobalFlagVisits(fs *flag.FlagSet, opts *globalOptions) {
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "server":
			opts.serverSetByFlag = true
		case "token":
			opts.tokenSetByFlag = true
		}
	})
}

func newSubcommandFlagSet(name string, opts *globalOptions) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	registerGlobalFlags(fs, opts)
	return fs
}

func parseSubcommandFlags(fs *flag.FlagSet, args []string, opts *globalOptions, ioCfg IO, strictConfig bool) ([]string, error) {
	pos, err := parseInterspersedFlags(fs, args, ioCfg.Out)
	if err != nil {
		return nil, err
	}
	recordGlobalFlagVisits(fs, opts)
	if err := resolveEffectiveOptions(opts, ioCfg, strictConfig); err != nil {
		return nil, err
	}
	return pos, nil
}

func resolveEffectiveOptions(opts *globalOptions, ioCfg IO, strictConfig bool) error {
	var savedCfg LocalConfig
	cfgPath, pathErr := resolveConfigPath(opts.configPath, ioCfg.Getenv)
	if pathErr == nil && cfgPath != "" {
		loaded, _, loadErr := loadLocalConfig(cfgPath)
		if loadErr != nil && strictConfig {
			return loadErr
		}
		if loadErr == nil {
			savedCfg = loaded
		}
	}

	if !opts.serverSetByFlag {
		envServer := strings.TrimSpace(ioCfg.Getenv("ARTIFACT_SERVER_URL"))
		if envServer == "" {
			envServer = strings.TrimSpace(ioCfg.Getenv("ARTIFACT_SERVER"))
		}
		switch {
		case envServer != "":
			opts.serverURL = envServer
		case strings.TrimSpace(savedCfg.Server) != "":
			opts.serverURL = strings.TrimSpace(savedCfg.Server)
		default:
			opts.serverURL = defaultServerURL
		}
	} else {
		opts.serverURL = strings.TrimSpace(opts.serverURL)
		if opts.serverURL == "" {
			opts.serverURL = defaultServerURL
		}
	}

	if !opts.tokenSetByFlag {
		if envTok := strings.TrimSpace(ioCfg.Getenv("ARTIFACT_TOKEN")); envTok != "" {
			opts.token = envTok
		} else if strings.TrimSpace(savedCfg.Token) != "" && serversMatch(opts.serverURL, savedCfg.Server) {
			opts.token = strings.TrimSpace(savedCfg.Token)
		}
	} else {
		opts.token = strings.TrimSpace(opts.token)
	}

	return nil
}

func normalizeServerURL(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.ToLower(trimmed)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	hostPort := host
	if port != "" {
		hostPort = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		hostPort = "[" + host + "]"
	}
	path := strings.TrimRight(u.Path, "/")
	return scheme + "://" + hostPort + path
}

func serversMatch(a, b string) bool {
	na := normalizeServerURL(a)
	nb := normalizeServerURL(b)
	return na != "" && na == nb
}

// parseInterspersedFlags allows flags and positional arguments in any order
// (for example, `artifact-cli list --json` or `artifact-cli logs art_1 --release rel_2`).
func parseInterspersedFlags(fs *flag.FlagSet, args []string, helpOut io.Writer) ([]string, error) {
	var flagArgs []string
	var posArgs []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			posArgs = append(posArgs, arg)
			continue
		}

		// Handle -flag=val or --flag=val
		if eq := strings.IndexByte(arg, '='); eq >= 0 {
			flagArgs = append(flagArgs, arg)
			continue
		}

		name := strings.TrimLeft(arg, "-")
		f := fs.Lookup(name)
		if f == nil {
			// Pass through so fs.Parse reports the canonical unknown flag error
			// or handles -h / --help.
			flagArgs = append(flagArgs, arg)
			continue
		}

		flagArgs = append(flagArgs, arg)
		if isBoolFlag(f) {
			continue
		}
		if i+1 < len(args) {
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}

	if err := fs.Parse(flagArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(helpOut)
			fs.Usage()
			return nil, flag.ErrHelp
		}
		return nil, &usageError{msg: err.Error()}
	}
	posArgs = append(posArgs, fs.Args()...)
	return posArgs, nil
}

type boolFlag interface {
	IsBoolFlag() bool
}

func isBoolFlag(f *flag.Flag) bool {
	if bf, ok := f.Value.(boolFlag); ok {
		return bf.IsBoolFlag()
	}
	return false
}

func detectJSONFlag(args []string) bool {
	out := false
	for _, a := range args {
		if a == "--" {
			break
		}
		switch a {
		case "--json", "-json", "--json=true", "-json=true", "--json=1", "-json=1":
			out = true
		case "--json=false", "-json=false", "--json=0", "-json=0":
			out = false
		}
	}
	return out
}

func printRootUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: artifact-cli [global flags] <command> [command flags] [args]

Global flags:
  --server <url>    Artifact server URL (env: ARTIFACT_SERVER_URL, ARTIFACT_SERVER; default: saved config or http://localhost:8080)
  --token <token>   Visitor Bearer token / PAT (env: ARTIFACT_TOKEN; default: saved config)
  --config <path>   Local config file path (env: ARTIFACT_CONFIG; default: ~/.config/catsco-artifacts/config.json)
  --json            Emit structured JSON output

Authentication commands:
  login     Authenticate via browser Device Flow (or --token <pat>) and save credentials locally
  whoami    Show the authenticated Visitor identity and active server
  logout    Remove locally stored credentials (pass --revoke to also revoke the PAT on the server)

Dev/Ops commands:
  create    Create a new Artifact
  deploy    Package and deploy a local directory or archive as a new Release
  logs      Fetch latest Release build/startup logs and live runtime logs
  rollback  Roll back an Artifact to a previous healthy Release
  fork      Fork a public Artifact into your own Artifact

Runtime collaboration commands:
  list      List visible Artifacts
  inspect   Inspect an Artifact's declared Actions and /SKILL.md guide
  call      Invoke a declared Action on a live dynamic Artifact`)
}

func writeJSONOut(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

type jsonErrorEnvelope struct {
	Error             string          `json:"error"`
	Code              string          `json:"code,omitempty"`
	Hint              string          `json:"hint,omitempty"`
	StatusCode        int             `json:"status_code,omitempty"`
	ReleaseID         string          `json:"release_id,omitempty"`
	BuildLog          string          `json:"build_log,omitempty"`
	GrantURL          string          `json:"grant_url,omitempty"`
	RetryAfterSeconds int             `json:"retry_after_seconds,omitempty"`
	Details           json.RawMessage `json:"details,omitempty"`
}

func writeCommandError(w io.Writer, asJSON bool, err error) {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		hint := apiErr.Hint
		if hint == "" && apiErr.StatusCode == http.StatusUnauthorized {
			hint = authLoginHint
		}
		if asJSON {
			_ = writeJSONOut(w, jsonErrorEnvelope{
				Error:             apiErr.Message,
				Code:              apiErr.Code,
				Hint:              hint,
				StatusCode:        apiErr.StatusCode,
				ReleaseID:         apiErr.ReleaseID,
				BuildLog:          apiErr.BuildLog,
				GrantURL:          apiErr.GrantURL,
				RetryAfterSeconds: apiErr.RetryAfterSeconds,
				Details:           apiErr.Details,
			})
			return
		}
		if apiErr.Code != "" {
			fmt.Fprintf(w, "error (%d %s): %s\n", apiErr.StatusCode, apiErr.Code, apiErr.Message)
		} else {
			fmt.Fprintf(w, "error (%d): %s\n", apiErr.StatusCode, apiErr.Message)
		}
		if hint != "" {
			fmt.Fprintf(w, "Hint: %s\n", hint)
		}
		if apiErr.GrantURL != "" {
			fmt.Fprintf(w, "Grant URL: %s\n", apiErr.GrantURL)
		}
		if apiErr.RetryAfterSeconds > 0 {
			fmt.Fprintf(w, "Retry after: %ds\n", apiErr.RetryAfterSeconds)
		}
		if apiErr.ReleaseID != "" {
			fmt.Fprintf(w, "release_id: %s\n", apiErr.ReleaseID)
		}
		if strings.TrimSpace(apiErr.BuildLog) != "" {
			fmt.Fprintf(w, "build_log:\n%s\n", strings.TrimRight(apiErr.BuildLog, "\n"))
		}
		return
	}

	if asJSON {
		_ = writeJSONOut(w, jsonErrorEnvelope{Error: err.Error()})
		return
	}
	fmt.Fprintf(w, "error: %s\n", err.Error())
}
