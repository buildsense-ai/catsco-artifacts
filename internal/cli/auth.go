package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

const authLoginHint = "Run 'artifact-cli login' to authenticate (or pass --token / set ARTIFACT_TOKEN)."

type loginCLIOutput struct {
	Authenticated bool   `json:"authenticated"`
	Server        string `json:"server"`
	UserID        string `json:"user_id,omitempty"`
	DisplayName   string `json:"display_name,omitempty"`
	AuthMethod    string `json:"auth_method,omitempty"`
	TokenID       string `json:"token_id,omitempty"`
	TokenPrefix   string `json:"token_prefix,omitempty"`
	Label         string `json:"label,omitempty"`
	ConfigPath    string `json:"config_path"`
}

type devicePromptEvent struct {
	Event           string `json:"event"`
	VerificationURL string `json:"verification_url"`
	UserCode        string `json:"user_code"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

type whoAmICLIOutput struct {
	Authenticated bool   `json:"authenticated"`
	Server        string `json:"server"`
	UserID        string `json:"user_id,omitempty"`
	DisplayName   string `json:"display_name,omitempty"`
	AuthMethod    string `json:"auth_method,omitempty"`
	TokenID       string `json:"token_id,omitempty"`
	TokenLabel    string `json:"token_label,omitempty"`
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
		label   string
		timeout time.Duration
	)
	fs.StringVar(&label, "label", "", "optional label for the minted Personal API Key")
	fs.DurationVar(&timeout, "timeout", 0, "optional maximum time to wait for browser approval (e.g. 5m)")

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
		saved := LocalConfig{
			Server:      strings.TrimRight(strings.TrimSpace(opts.serverURL), "/"),
			Token:       token,
			UserID:      whoami.UserID,
			DisplayName: whoami.DisplayName,
			TokenID:     whoami.TokenID,
			Label:       finalLabel,
		}
		if err := saveLocalConfig(cfgPath, saved); err != nil {
			return err
		}
		out := loginCLIOutput{
			Authenticated: true,
			Server:        saved.Server,
			UserID:        saved.UserID,
			DisplayName:   saved.DisplayName,
			AuthMethod:    whoami.AuthMethod,
			TokenID:       saved.TokenID,
			Label:         saved.Label,
			ConfigPath:    cfgPath,
		}
		if opts.jsonOut {
			return writeJSONOut(ioCfg.Out, out)
		}
		printLoginSuccessText(ioCfg.Out, out)
		return nil
	}

	// Interactive Device Flow mode.
	reqLabel := strings.TrimSpace(label)
	if reqLabel == "" {
		reqLabel = defaultDeviceLabel()
	}

	anonOpts := *opts
	anonOpts.token = ""
	client := newAPIClient(anonOpts)

	startResp, err := client.StartDeviceAuth(ctx, contract.DeviceStartRequest{
		Label: reqLabel,
	})
	if err != nil {
		return err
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

	interval := time.Duration(startResp.Interval) * time.Second
	if interval <= 0 {
		interval = 2 * time.Second
	}
	waitLimit := timeout
	if waitLimit <= 0 {
		if startResp.ExpiresIn > 0 {
			waitLimit = time.Duration(startResp.ExpiresIn) * time.Second
		} else {
			waitLimit = 10 * time.Minute
		}
	}
	deadline := time.Now().Add(waitLimit)

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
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

		pollResp, err := client.PollDeviceAuth(ctx, startResp.DeviceCode)
		if err != nil {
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
				finalLabel = reqLabel
			}
			saved := LocalConfig{
				Server:      strings.TrimRight(strings.TrimSpace(opts.serverURL), "/"),
				Token:       pollResp.Token,
				UserID:      pollResp.UserID,
				DisplayName: pollResp.DisplayName,
				TokenID:     pollResp.TokenID,
				Label:       finalLabel,
			}
			if err := saveLocalConfig(cfgPath, saved); err != nil {
				return err
			}
			out := loginCLIOutput{
				Authenticated: true,
				Server:        saved.Server,
				UserID:        saved.UserID,
				DisplayName:   saved.DisplayName,
				AuthMethod:    "pat",
				TokenID:       saved.TokenID,
				TokenPrefix:   pollResp.TokenPrefix,
				Label:         saved.Label,
				ConfigPath:    cfgPath,
			}
			if opts.jsonOut {
				return writeJSONOut(ioCfg.Out, out)
			}
			printLoginSuccessText(ioCfg.Out, out)
			return nil
		case contract.DeviceCodeStatusExpired:
			return errors.New("device authorization expired; run 'artifact-cli login' to try again")
		default:
			return fmt.Errorf("unexpected device authorization status %q", pollResp.Status)
		}
	}
}

func printLoginSuccessText(w interface{ Write([]byte) (int, error) }, out loginCLIOutput) {
	if out.DisplayName != "" && out.UserID != "" {
		fmt.Fprintf(w, "Logged in as %s (%s)\n", out.DisplayName, out.UserID)
	} else if out.UserID != "" {
		fmt.Fprintf(w, "Logged in as %s\n", out.UserID)
	} else {
		fmt.Fprintln(w, "Logged in")
	}
	fmt.Fprintf(w, "Server: %s\n", out.Server)
	if out.Label != "" && out.TokenID != "" {
		fmt.Fprintf(w, "Token:  %s (%s)\n", out.Label, out.TokenID)
	} else if out.Label != "" {
		fmt.Fprintf(w, "Token:  %s\n", out.Label)
	} else if out.TokenID != "" {
		fmt.Fprintf(w, "Token:  %s\n", out.TokenID)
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
		Authenticated: resp.Authenticated,
		Server:        strings.TrimRight(strings.TrimSpace(opts.serverURL), "/"),
		UserID:        resp.UserID,
		DisplayName:   resp.DisplayName,
		AuthMethod:    resp.AuthMethod,
		TokenID:       resp.TokenID,
		TokenLabel:    resp.TokenLabel,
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
	if out.TokenLabel != "" && out.TokenID != "" {
		fmt.Fprintf(ioCfg.Out, "Token:       %s (%s)\n", out.TokenLabel, out.TokenID)
	} else if out.TokenLabel != "" {
		fmt.Fprintf(ioCfg.Out, "Token:       %s\n", out.TokenLabel)
	} else if out.TokenID != "" {
		fmt.Fprintf(ioCfg.Out, "Token:       %s\n", out.TokenID)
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
		if effectiveToken == "" {
			effectiveToken = strings.TrimSpace(savedCfg.Token)
		}
		tokenID := ""
		if savedCfg.Token != "" && effectiveToken == strings.TrimSpace(savedCfg.Token) {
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
