package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

const authLoginHint = "Run 'artifact-cli login' to authenticate (or pass --token / set ARTIFACT_TOKEN)."

type loginCLIOutput struct {
	Authenticated bool                `json:"authenticated"`
	Server        string              `json:"server"`
	UserID        string              `json:"user_id,omitempty"`
	DisplayName   string              `json:"display_name,omitempty"`
	AuthMethod    contract.AuthMethod `json:"auth_method,omitempty"`
	TokenID       string              `json:"token_id,omitempty"`
	TokenPrefix   string              `json:"token_prefix,omitempty"`
	Label         string              `json:"label,omitempty"`
	ConfigPath    string              `json:"config_path"`
}

type devicePromptEvent struct {
	Event           string `json:"event"`
	VerificationURL string `json:"verification_url"`
	UserCode        string `json:"user_code"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

type whoAmICLIOutput struct {
	contract.WhoAmIResponse
	Server string `json:"server"`
}

type logoutCLIOutput struct {
	LoggedOut  bool   `json:"logged_out"`
	Removed    bool   `json:"removed"`
	Revoked    bool   `json:"revoked"`
	TokenID    string `json:"token_id,omitempty"`
	ConfigPath string `json:"config_path"`
}

func defaultDeviceLabel() string {
	host, err := os.Hostname()
	host = strings.TrimSpace(host)
	if err != nil || host == "" {
		return "artifact-cli"
	}
	return fmt.Sprintf("artifact-cli (%s)", host)
}

func runLogin(ctx context.Context, args []string, opts *globalOptions, ioCfg IO) error {
	fs := newSubcommandFlagSet("login", opts)

	var (
		label      string
		timeout    time.Duration
		startOnly  bool
		finishCode string
	)
	fs.StringVar(&label, "label", "", "optional label for the minted Personal API Key")
	fs.DurationVar(&timeout, "timeout", 0, "optional maximum time to wait for browser approval (e.g. 5m)")
	fs.BoolVar(&startOnly, "start", false, "initiate Device Flow login, print verification details, and exit without polling")
	fs.StringVar(&finishCode, "finish", "", "complete a previously started Device Flow login by polling the given device_code")

	pos, err := parseSubcommandFlags(fs, args, opts, ioCfg, false)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return &usageError{msg: fmt.Sprintf("unexpected extra arguments: %s", strings.Join(pos, " "))}
	}

	var finishSet bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "finish" {
			finishSet = true
		}
	})

	if startOnly && finishSet {
		return &usageError{msg: "--start and --finish cannot be used together"}
	}
	if startOnly && opts.tokenSetByFlag {
		return &usageError{msg: "--start and --token cannot be used together"}
	}
	if finishSet && opts.tokenSetByFlag {
		return &usageError{msg: "--finish and --token cannot be used together"}
	}
	if timeout < 0 {
		return &usageError{msg: "--timeout must not be negative"}
	}
	if finishSet && strings.TrimSpace(finishCode) == "" {
		return &usageError{msg: "--finish value must not be empty"}
	}

	cfgPath, err := resolveConfigPath(opts.configPath, ioCfg.Getenv)
	if err != nil {
		return err
	}

	// Direct PAT login mode: `artifact-cli login --token <pat>`
	if opts.tokenSetByFlag {
		token := strings.TrimSpace(opts.token)
		if token == "" {
			return &usageError{msg: "--token value must not be empty"}
		}
		client := newAPIClient(*opts)
		whoami, err := client.WhoAmI(ctx)
		if err != nil {
			return err
		}
		finalLabel := strings.TrimSpace(whoami.TokenLabel)
		if finalLabel == "" {
			finalLabel = strings.TrimSpace(label)
		}
		return saveAndEmitLogin(cfgPath, opts, ioCfg, LocalConfig{
			Server:      strings.TrimRight(strings.TrimSpace(opts.serverURL), "/"),
			Token:       token,
			UserID:      whoami.UserID,
			DisplayName: whoami.DisplayName,
			TokenID:     whoami.TokenID,
			Label:       finalLabel,
		}, whoami.AuthMethod, "")
	}

	anonOpts := *opts
	anonOpts.token = ""
	client := newAPIClient(anonOpts)

	// Two-step non-blocking finish mode: `artifact-cli login --finish <device_code>`
	if finishSet {
		return pollDeviceAuthAndSave(ctx, client, opts, ioCfg, deviceAuthPollParams{
			deviceCode:      strings.TrimSpace(finishCode),
			fallbackLabel:   strings.TrimSpace(label),
			cfgPath:         cfgPath,
			initialInterval: 2 * time.Second,
			waitLimit:       timeout,
			skipInitialWait: true,
			twoStepFinish:   true,
		})
	}

	// Device Flow start (used by both `--start` and single-step blocking `login`).
	reqLabel := strings.TrimSpace(label)
	if reqLabel == "" {
		reqLabel = defaultDeviceLabel()
	}

	startResp, err := client.StartDeviceAuth(ctx, contract.DeviceStartRequest{
		Label: reqLabel,
	})
	if err != nil {
		return err
	}

	if startOnly {
		if opts.jsonOut {
			return writeJSONOut(ioCfg.Out, startResp)
		}
		fmt.Fprintln(ioCfg.Out, "Open this URL in your browser to approve CLI login:")
		fmt.Fprintf(ioCfg.Out, "  %s\n", startResp.VerificationURL)
		fmt.Fprintf(ioCfg.Out, "Verification code: %s\n", startResp.UserCode)
		fmt.Fprintf(ioCfg.Out, "Device code:       %s\n", startResp.DeviceCode)
		fmt.Fprintf(ioCfg.Out, "Expires in:        %ds\n", startResp.ExpiresIn)
		fmt.Fprintf(ioCfg.Out, "Poll interval:     %ds\n", startResp.Interval)
		fmt.Fprintf(ioCfg.Out, "Next step:         artifact-cli login --finish %s\n", startResp.DeviceCode)
		return nil
	}

	if opts.jsonOut {
		evtBytes, _ := json.Marshal(devicePromptEvent{
			Event:           "device_code",
			VerificationURL: startResp.VerificationURL,
			UserCode:        startResp.UserCode,
			ExpiresIn:       startResp.ExpiresIn,
			Interval:        startResp.Interval,
		})
		fmt.Fprintln(ioCfg.Err, string(evtBytes))
	} else {
		fmt.Fprintln(ioCfg.Out, "Open this URL in your browser to approve CLI login:")
		fmt.Fprintf(ioCfg.Out, "  %s\n", startResp.VerificationURL)
		fmt.Fprintf(ioCfg.Out, "Verification code: %s\n", startResp.UserCode)
		fmt.Fprintln(ioCfg.Out, "Waiting for browser approval...")
	}

	waitLimit := timeout
	if waitLimit <= 0 && startResp.ExpiresIn > 0 {
		waitLimit = time.Duration(startResp.ExpiresIn) * time.Second
	}
	return pollDeviceAuthAndSave(ctx, client, opts, ioCfg, deviceAuthPollParams{
		deviceCode:      startResp.DeviceCode,
		fallbackLabel:   reqLabel,
		cfgPath:         cfgPath,
		initialInterval: time.Duration(startResp.Interval) * time.Second,
		waitLimit:       waitLimit,
		skipInitialWait: false,
		twoStepFinish:   false,
	})
}

type deviceAuthPollParams struct {
	deviceCode      string
	fallbackLabel   string
	cfgPath         string
	initialInterval time.Duration
	waitLimit       time.Duration
	skipInitialWait bool
	twoStepFinish   bool
}

func pollDeviceAuthAndSave(
	ctx context.Context,
	client *apiClient,
	opts *globalOptions,
	ioCfg IO,
	params deviceAuthPollParams,
) error {
	interval := params.initialInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	waitLimit := params.waitLimit
	if waitLimit <= 0 {
		waitLimit = 10 * time.Minute
	}
	deadline := time.Now().Add(waitLimit)

	first := true
	for {
		if !first || !params.skipInitialWait {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				if params.twoStepFinish {
					return errors.New("timed out waiting for browser approval; confirm the browser prompt and run 'artifact-cli login --finish <device_code>' again, or run 'artifact-cli login --start' to start over")
				}
				return errors.New("timed out waiting for browser approval; run 'artifact-cli login' to try again")
			}
			sleepFor := interval
			if sleepFor > remaining {
				sleepFor = remaining
			}
			timer := time.NewTimer(sleepFor)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		first = false

		pollResp, err := client.PollDeviceAuth(ctx, params.deviceCode)
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				switch {
				case apiErr.Code == "device_code_consumed":
					apiErr.Hint = "This device code has already been used. Run 'artifact-cli login --start' (or 'artifact-cli login') to start a new login."
				case apiErr.Code == "device_code_expired":
					apiErr.Hint = "This device code has expired. Run 'artifact-cli login --start' (or 'artifact-cli login') to start a new login."
				case apiErr.StatusCode == http.StatusNotFound:
					apiErr.Hint = "Check the device_code from 'artifact-cli login --start' or run 'artifact-cli login --start' to start a new login."
				}
			}
			return err
		}
		switch pollResp.Status {
		case contract.DeviceCodeStatusPending:
			if pollResp.Interval > 0 {
				interval = time.Duration(pollResp.Interval) * time.Second
			}
			continue
		case contract.DeviceCodeStatusApproved:
			if strings.TrimSpace(pollResp.Token) == "" {
				return errors.New("server approved login without returning an API token")
			}
			finalLabel := strings.TrimSpace(pollResp.Label)
			if finalLabel == "" {
				finalLabel = params.fallbackLabel
			}
			return saveAndEmitLogin(params.cfgPath, opts, ioCfg, LocalConfig{
				Server:      strings.TrimRight(strings.TrimSpace(opts.serverURL), "/"),
				Token:       pollResp.Token,
				UserID:      pollResp.UserID,
				DisplayName: pollResp.DisplayName,
				TokenID:     pollResp.TokenID,
				Label:       finalLabel,
			}, contract.AuthMethodPAT, pollResp.TokenPrefix)
		case contract.DeviceCodeStatusExpired:
			return errors.New("device authorization expired; run 'artifact-cli login --start' or 'artifact-cli login' to try again")
		default:
			return fmt.Errorf("unexpected device authorization status %q", pollResp.Status)
		}
	}
}

func saveAndEmitLogin(cfgPath string, opts *globalOptions, ioCfg IO, saved LocalConfig, authMethod contract.AuthMethod, tokenPrefix string) error {
	if err := saveLocalConfig(cfgPath, saved); err != nil {
		return err
	}
	out := loginCLIOutput{
		Authenticated: true,
		Server:        saved.Server,
		UserID:        saved.UserID,
		DisplayName:   saved.DisplayName,
		AuthMethod:    authMethod,
		TokenID:       saved.TokenID,
		TokenPrefix:   tokenPrefix,
		Label:         saved.Label,
		ConfigPath:    cfgPath,
	}
	if opts.jsonOut {
		return writeJSONOut(ioCfg.Out, out)
	}
	printLoginSuccessText(ioCfg.Out, out)
	return nil
}

func formatTokenDisplay(label, tokenID string) string {
	switch {
	case label != "" && tokenID != "":
		return fmt.Sprintf("%s (%s)", label, tokenID)
	case label != "":
		return label
	default:
		return tokenID
	}
}

func printLoginSuccessText(w io.Writer, out loginCLIOutput) {
	if out.DisplayName != "" && out.UserID != "" {
		fmt.Fprintf(w, "Logged in as %s (%s)\n", out.DisplayName, out.UserID)
	} else if out.UserID != "" {
		fmt.Fprintf(w, "Logged in as %s\n", out.UserID)
	} else {
		fmt.Fprintln(w, "Logged in")
	}
	fmt.Fprintf(w, "Server: %s\n", out.Server)
	if tok := formatTokenDisplay(out.Label, out.TokenID); tok != "" {
		fmt.Fprintf(w, "Token:  %s\n", tok)
	}
	fmt.Fprintf(w, "Config: %s\n", out.ConfigPath)
}

func runWhoAmI(ctx context.Context, args []string, opts *globalOptions, ioCfg IO) error {
	fs := newSubcommandFlagSet("whoami", opts)

	pos, err := parseSubcommandFlags(fs, args, opts, ioCfg, true)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return &usageError{msg: fmt.Sprintf("unexpected extra arguments: %s", strings.Join(pos, " "))}
	}

	if strings.TrimSpace(opts.token) == "" {
		return &APIError{
			StatusCode: http.StatusUnauthorized,
			Code:       "unauthorized",
			Message:    "not logged in",
		}
	}

	client := newAPIClient(*opts)
	resp, err := client.WhoAmI(ctx)
	if err != nil {
		return err
	}

	out := whoAmICLIOutput{
		WhoAmIResponse: resp,
		Server:         strings.TrimRight(strings.TrimSpace(opts.serverURL), "/"),
	}
	if opts.jsonOut {
		return writeJSONOut(ioCfg.Out, out)
	}
	if out.DisplayName != "" {
		fmt.Fprintf(ioCfg.Out, "User:        %s (%s)\n", out.DisplayName, out.UserID)
	} else {
		fmt.Fprintf(ioCfg.Out, "User:        %s\n", out.UserID)
	}
	fmt.Fprintf(ioCfg.Out, "Server:      %s\n", out.Server)
	if out.AuthMethod != "" {
		fmt.Fprintf(ioCfg.Out, "AuthMethod:  %s\n", out.AuthMethod)
	}
	if tok := formatTokenDisplay(out.TokenLabel, out.TokenID); tok != "" {
		fmt.Fprintf(ioCfg.Out, "Token:       %s\n", tok)
	}
	return nil
}

func runLogout(ctx context.Context, args []string, opts *globalOptions, ioCfg IO) error {
	fs := newSubcommandFlagSet("logout", opts)

	var revoke bool
	fs.BoolVar(&revoke, "revoke", false, "also revoke the stored Personal API Key on the server")

	pos, err := parseSubcommandFlags(fs, args, opts, ioCfg, false)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return &usageError{msg: fmt.Sprintf("unexpected extra arguments: %s", strings.Join(pos, " "))}
	}

	cfgPath, err := resolveConfigPath(opts.configPath, ioCfg.Getenv)
	if err != nil {
		return err
	}

	savedCfg, _, _ := loadLocalConfig(cfgPath)

	revoked := false
	revokedTokenID := ""
	if revoke {
		effectiveToken := strings.TrimSpace(opts.token)
		if effectiveToken == "" && serversMatch(opts.serverURL, savedCfg.Server) {
			effectiveToken = strings.TrimSpace(savedCfg.Token)
		}
		tokenID := ""
		if savedCfg.Token != "" && effectiveToken == strings.TrimSpace(savedCfg.Token) && serversMatch(opts.serverURL, savedCfg.Server) {
			tokenID = strings.TrimSpace(savedCfg.TokenID)
		}
		if effectiveToken != "" {
			revokeOpts := *opts
			revokeOpts.token = effectiveToken
			client := newAPIClient(revokeOpts)
			if tokenID == "" {
				if whoami, err := client.WhoAmI(ctx); err == nil {
					tokenID = strings.TrimSpace(whoami.TokenID)
				}
			}
			if tokenID != "" {
				if err := client.RevokeToken(ctx, tokenID); err != nil {
					var apiErr *APIError
					if !errors.As(err, &apiErr) || (apiErr.StatusCode != http.StatusNotFound && apiErr.StatusCode != http.StatusUnauthorized) {
						return err
					}
				} else {
					revoked = true
					revokedTokenID = tokenID
				}
			}
		}
	}

	removed, err := removeLocalConfig(cfgPath)
	if err != nil {
		return err
	}

	out := logoutCLIOutput{
		LoggedOut:  true,
		Removed:    removed,
		Revoked:    revoked,
		TokenID:    revokedTokenID,
		ConfigPath: cfgPath,
	}
	if opts.jsonOut {
		return writeJSONOut(ioCfg.Out, out)
	}
	if revoked {
		fmt.Fprintf(ioCfg.Out, "Revoked API key %s\n", revokedTokenID)
	}
	if removed {
		fmt.Fprintf(ioCfg.Out, "Logged out (removed %s)\n", cfgPath)
	} else {
		fmt.Fprintf(ioCfg.Out, "Already logged out (no config at %s)\n", cfgPath)
	}
	return nil
}
