package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func runCreate(ctx context.Context, args []string, opts *globalOptions, ioCfg IO) error {
	fs := newSubcommandFlagSet("create", opts)

	var (
		slug        string
		title       string
		description string
		visibility  string
		template    string
	)
	fs.StringVar(&slug, "slug", "", "unique Artifact subdomain slug")
	fs.StringVar(&title, "title", "", "Artifact display title")
	fs.StringVar(&description, "description", "", "Artifact description")
	fs.StringVar(&visibility, "visibility", string(contract.VisibilityPrivate), "visibility: private, friends, or public")
	fs.StringVar(&template, "template", "", "optional starter template: static, node, or python")

	pos, err := parseSubcommandFlags(fs, args, opts, ioCfg, true)
	if err != nil {
		return err
	}
	if strings.TrimSpace(slug) == "" && len(pos) > 0 {
		slug = pos[0]
		pos = pos[1:]
	}
	if strings.TrimSpace(slug) == "" {
		return &usageError{msg: "usage: artifact-cli create [flags] <slug>"}
	}
	if len(pos) > 0 {
		return &usageError{msg: fmt.Sprintf("unexpected extra arguments: %s", strings.Join(pos, " "))}
	}

	vis := contract.Visibility(strings.TrimSpace(visibility))
	if err := vis.Validate(); err != nil {
		return &usageError{msg: err.Error()}
	}

	client := newAPIClient(*opts)
	art, err := client.CreateArtifact(ctx, contract.CreateArtifactRequest{
		Slug:        strings.TrimSpace(slug),
		Title:       strings.TrimSpace(title),
		Description: strings.TrimSpace(description),
		Visibility:  vis,
		Template:    strings.TrimSpace(template),
	})
	if err != nil {
		return err
	}

	if opts.jsonOut {
		return writeJSONOut(ioCfg.Out, art)
	}
	printArtifactText(ioCfg.Out, art)
	return nil
}

func runList(ctx context.Context, args []string, opts *globalOptions, ioCfg IO) error {
	fs := newSubcommandFlagSet("list", opts)

	var (
		mine       bool
		visibility string
	)
	fs.BoolVar(&mine, "mine", false, "list only Artifacts owned by the authenticated Visitor")
	fs.StringVar(&visibility, "visibility", "", "filter by visibility: private, friends, or public")

	pos, err := parseSubcommandFlags(fs, args, opts, ioCfg, true)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return &usageError{msg: fmt.Sprintf("unexpected extra arguments: %s", strings.Join(pos, " "))}
	}
	if strings.TrimSpace(visibility) != "" {
		if err := contract.Visibility(strings.TrimSpace(visibility)).Validate(); err != nil {
			return &usageError{msg: err.Error()}
		}
	}

	client := newAPIClient(*opts)
	resp, err := client.ListArtifacts(ctx, mine, visibility)
	if err != nil {
		return err
	}

	if opts.jsonOut {
		return writeJSONOut(ioCfg.Out, resp)
	}
	if len(resp.Artifacts) == 0 {
		fmt.Fprintln(ioCfg.Out, "No artifacts found.")
		return nil
	}
	tw := tabwriter.NewWriter(ioCfg.Out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSLUG\tVISIBILITY\tMODE\tTITLE\tURL")
	for _, art := range resp.Artifacts {
		mode := string(art.Mode)
		if mode == "" {
			mode = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			art.ID, art.Slug, art.Visibility, mode, art.Title, art.URL)
	}
	return tw.Flush()
}

func printArtifactText(w io.Writer, art contract.Artifact) {
	fmt.Fprintf(w, "ID:          %s\n", art.ID)
	fmt.Fprintf(w, "Slug:        %s\n", art.Slug)
	fmt.Fprintf(w, "Title:       %s\n", art.Title)
	if art.Description != "" {
		fmt.Fprintf(w, "Description: %s\n", art.Description)
	}
	fmt.Fprintf(w, "Visibility:  %s\n", art.Visibility)
	if art.Mode != "" {
		fmt.Fprintf(w, "Mode:        %s\n", art.Mode)
	}
	if art.LiveReleaseID != "" {
		fmt.Fprintf(w, "LiveRelease: %s\n", art.LiveReleaseID)
	}
	if art.ForkedFromID != "" {
		fmt.Fprintf(w, "ForkedFrom:  %s\n", art.ForkedFromID)
	}
	if art.URL != "" {
		fmt.Fprintf(w, "URL:         %s\n", art.URL)
	}
	if art.GitURL != "" {
		fmt.Fprintf(w, "GitURL:      %s\n", art.GitURL)
	}
}

func runDeploy(ctx context.Context, args []string, opts *globalOptions, ioCfg IO) error {
	fs := newSubcommandFlagSet("deploy", opts)

	var sourceDir string
	fs.StringVar(&sourceDir, "dir", "", "local directory or archive path to deploy (default: .)")
	fs.StringVar(&sourceDir, "path", "", "alias for --dir")

	pos, err := parseSubcommandFlags(fs, args, opts, ioCfg, true)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return &usageError{msg: "usage: artifact-cli deploy [flags] <artifact-id-or-slug> [dir-or-archive]"}
	}
	artifactID := strings.TrimSpace(pos[0])
	if len(pos) >= 2 && strings.TrimSpace(sourceDir) == "" {
		sourceDir = pos[1]
		pos = pos[2:]
	} else {
		pos = pos[1:]
	}
	if len(pos) > 0 {
		return &usageError{msg: fmt.Sprintf("unexpected extra arguments: %s", strings.Join(pos, " "))}
	}
	if strings.TrimSpace(sourceDir) == "" {
		sourceDir = "."
	}

	archiveBytes, contentType, err := packDeploySource(sourceDir)
	if err != nil {
		return err
	}

	client := newAPIClient(*opts)
	resp, err := client.DeployArchive(ctx, artifactID, archiveBytes, contentType)
	if err != nil {
		return err
	}

	if opts.jsonOut {
		return writeJSONOut(ioCfg.Out, resp)
	}
	printReleasePromotionText(ioCfg.Out, "Deployed", resp.Artifact, resp.Release)
	return nil
}

func runLogs(ctx context.Context, args []string, opts *globalOptions, ioCfg IO) error {
	fs := newSubcommandFlagSet("logs", opts)

	var releaseID string
	fs.StringVar(&releaseID, "release", "", "specific Release ID (defaults to latest Release and live runtime logs)")

	pos, err := parseSubcommandFlags(fs, args, opts, ioCfg, true)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return &usageError{msg: "usage: artifact-cli logs [flags] <artifact-id-or-slug>"}
	}
	artifactID := strings.TrimSpace(pos[0])
	releaseID = strings.TrimSpace(releaseID)

	client := newAPIClient(*opts)
	if releaseID != "" {
		resp, err := client.GetReleaseLogs(ctx, artifactID, releaseID)
		if err != nil {
			return err
		}
		if opts.jsonOut {
			return writeJSONOut(ioCfg.Out, resp)
		}
		fmt.Fprintf(ioCfg.Out, "Artifact:  %s\n", resp.ArtifactID)
		fmt.Fprintf(ioCfg.Out, "Release:   %s (v%d)\n", resp.ReleaseID, resp.Version)
		fmt.Fprintf(ioCfg.Out, "Mode:      %s\n", resp.Mode)
		fmt.Fprintf(ioCfg.Out, "Status:    %s\n", resp.Status)
		if resp.CommitSHA != "" {
			fmt.Fprintf(ioCfg.Out, "Commit:    %s\n", resp.CommitSHA)
		}
		if resp.ErrorMessage != "" {
			fmt.Fprintf(ioCfg.Out, "Error:     %s\n", resp.ErrorMessage)
		}
		if strings.TrimSpace(resp.BuildLog) != "" {
			fmt.Fprintln(ioCfg.Out, "---")
			fmt.Fprintln(ioCfg.Out, strings.TrimRight(resp.BuildLog, "\n"))
		}
		return nil
	}

	resp, err := client.GetLogs(ctx, artifactID)
	if err != nil {
		return err
	}
	if opts.jsonOut {
		return writeJSONOut(ioCfg.Out, resp)
	}
	status := resp.Status
	if status == "" {
		status = resp.ReleaseStatus
	}
	fmt.Fprintf(ioCfg.Out, "Artifact:  %s\n", resp.ArtifactID)
	if resp.ReleaseID != "" && resp.LiveReleaseID != "" && resp.LiveReleaseID != resp.ReleaseID {
		fmt.Fprintf(ioCfg.Out, "Latest Release: %s\n", formatReleaseSummary(resp.ReleaseID, resp.Version, string(status)))
		fmt.Fprintf(ioCfg.Out, "Live Release: %s\n", formatReleaseSummary(resp.LiveReleaseID, resp.LiveVersion, string(contract.ReleaseStatusLive)))
	} else if resp.ReleaseID != "" {
		if resp.Version > 0 {
			fmt.Fprintf(ioCfg.Out, "Release:   %s (v%d)\n", resp.ReleaseID, resp.Version)
		} else {
			fmt.Fprintf(ioCfg.Out, "Release:   %s\n", resp.ReleaseID)
		}
	}
	if resp.Mode != "" {
		fmt.Fprintf(ioCfg.Out, "Mode:      %s\n", resp.Mode)
	}
	if status != "" {
		fmt.Fprintf(ioCfg.Out, "Status:    %s\n", status)
	}
	if resp.RuntimeStatus != "" {
		fmt.Fprintf(ioCfg.Out, "Runtime:   %s\n", resp.RuntimeStatus)
	}
	if resp.CommitSHA != "" {
		fmt.Fprintf(ioCfg.Out, "Commit:    %s\n", resp.CommitSHA)
	}
	if resp.ErrorMessage != "" {
		fmt.Fprintf(ioCfg.Out, "Error:     %s\n", resp.ErrorMessage)
	}
	if strings.TrimSpace(resp.BuildLog) != "" {
		fmt.Fprintln(ioCfg.Out, "--- Build / Startup Log ---")
		fmt.Fprintln(ioCfg.Out, strings.TrimRight(resp.BuildLog, "\n"))
	}
	if strings.TrimSpace(resp.RuntimeLog) != "" {
		fmt.Fprintln(ioCfg.Out, "--- Runtime Log ---")
		fmt.Fprintln(ioCfg.Out, strings.TrimRight(resp.RuntimeLog, "\n"))
	}
	return nil
}

func formatReleaseSummary(id string, version int, status string) string {
	switch {
	case version > 0 && status != "":
		return fmt.Sprintf("%s (v%d, %s)", id, version, status)
	case version > 0:
		return fmt.Sprintf("%s (v%d)", id, version)
	case status != "":
		return fmt.Sprintf("%s (%s)", id, status)
	default:
		return id
	}
}

func printReleasePromotionText(w io.Writer, verb string, art contract.Artifact, rel contract.Release) {
	fmt.Fprintf(w, "%s Artifact %s (%s)\n", verb, art.ID, art.Slug)
	fmt.Fprintf(w, "Release:     %s (v%d)\n", rel.ID, rel.Version)
	fmt.Fprintf(w, "Mode:        %s\n", rel.Mode)
	fmt.Fprintf(w, "Status:      %s\n", rel.Status)
	if rel.CommitSHA != "" {
		fmt.Fprintf(w, "Commit:      %s\n", rel.CommitSHA)
	}
	if art.URL != "" {
		fmt.Fprintf(w, "URL:         %s\n", art.URL)
	}
}

func runRollback(ctx context.Context, args []string, opts *globalOptions, ioCfg IO) error {
	fs := newSubcommandFlagSet("rollback", opts)

	var releaseID string
	fs.StringVar(&releaseID, "release", "", "target healthy Release ID (defaults to previous healthy Release)")

	pos, err := parseSubcommandFlags(fs, args, opts, ioCfg, true)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return &usageError{msg: "usage: artifact-cli rollback [flags] <artifact-id-or-slug>"}
	}
	artifactID := strings.TrimSpace(pos[0])

	client := newAPIClient(*opts)
	resp, err := client.Rollback(ctx, artifactID, releaseID)
	if err != nil {
		return err
	}

	if opts.jsonOut {
		return writeJSONOut(ioCfg.Out, resp)
	}
	printReleasePromotionText(ioCfg.Out, "Rolled back", resp.Artifact, resp.Release)
	return nil
}

func runFork(ctx context.Context, args []string, opts *globalOptions, ioCfg IO) error {
	fs := newSubcommandFlagSet("fork", opts)

	var (
		slug        string
		title       string
		description string
		visibility  string
	)
	fs.StringVar(&slug, "slug", "", "optional slug for the forked Artifact")
	fs.StringVar(&title, "title", "", "optional title for the forked Artifact")
	fs.StringVar(&description, "description", "", "optional description for the forked Artifact")
	fs.StringVar(&visibility, "visibility", "", "optional visibility: private, friends, or public")

	pos, err := parseSubcommandFlags(fs, args, opts, ioCfg, true)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return &usageError{msg: "usage: artifact-cli fork [flags] <artifact-id-or-slug>"}
	}
	artifactID := strings.TrimSpace(pos[0])

	var vis contract.Visibility
	if strings.TrimSpace(visibility) != "" {
		vis = contract.Visibility(strings.TrimSpace(visibility))
		if err := vis.Validate(); err != nil {
			return &usageError{msg: err.Error()}
		}
	}

	client := newAPIClient(*opts)
	forked, err := client.Fork(ctx, artifactID, contract.ForkArtifactRequest{
		Slug:        strings.TrimSpace(slug),
		Title:       strings.TrimSpace(title),
		Description: strings.TrimSpace(description),
		Visibility:  vis,
	})
	if err != nil {
		return err
	}

	if opts.jsonOut {
		return writeJSONOut(ioCfg.Out, forked)
	}
	printArtifactText(ioCfg.Out, forked)
	return nil
}

func runInspect(ctx context.Context, args []string, opts *globalOptions, ioCfg IO) error {
	fs := newSubcommandFlagSet("inspect", opts)

	pos, err := parseSubcommandFlags(fs, args, opts, ioCfg, true)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return &usageError{msg: "usage: artifact-cli inspect [flags] <artifact-id-or-slug>"}
	}
	artifactID := strings.TrimSpace(pos[0])

	client := newAPIClient(*opts)
	resp, err := client.Inspect(ctx, artifactID)
	if err != nil {
		return err
	}

	if opts.jsonOut {
		return writeJSONOut(ioCfg.Out, resp)
	}
	printInspectText(ioCfg.Out, resp)
	return nil
}

func printInspectText(w io.Writer, m contract.ArtifactManifestResponse) {
	fmt.Fprintf(w, "Artifact:    %s (%s)\n", m.AppID, m.Slug)
	fmt.Fprintf(w, "Title:       %s\n", m.Title)
	if m.Description != "" {
		fmt.Fprintf(w, "Description: %s\n", m.Description)
	}
	fmt.Fprintf(w, "Visibility:  %s\n", m.Visibility)
	fmt.Fprintf(w, "Mode:        %s\n", m.Mode)
	fmt.Fprintf(w, "Release:     %s (v%d)\n", m.ReleaseID, m.Version)
	if m.URL != "" {
		fmt.Fprintf(w, "URL:         %s\n", m.URL)
	}

	if m.SessionInjection != nil {
		fmt.Fprintln(w, "\nSession Injection (session_injection):")
		fmt.Fprintf(w, "  enabled:      %t\n", m.SessionInjection.Enabled)
		if m.SessionInjection.DefaultMode != "" {
			fmt.Fprintf(w, "  default_mode: %s\n", m.SessionInjection.DefaultMode)
		}
		if reason := strings.TrimSpace(m.SessionInjection.Reason); reason != "" {
			fmt.Fprintf(w, "  reason:       %s\n", reason)
		}
	}

	fmt.Fprintln(w, "\nActions:")
	if len(m.Actions) == 0 {
		fmt.Fprintln(w, "  (none declared)")
	} else {
		for _, a := range m.Actions {
			fmt.Fprintf(w, "  - %s  [%s %s] (%s)\n", a.Name, a.NormalizedMethod(), a.Path, formatActionPolicy(a))
			if strings.TrimSpace(a.Description) != "" {
				fmt.Fprintf(w, "      %s\n", strings.TrimSpace(a.Description))
			}
			if len(bytes.TrimSpace(a.InputSchema)) > 0 {
				fmt.Fprintf(w, "      input_schema: %s\n", compactJSON(a.InputSchema))
			}
			if len(bytes.TrimSpace(a.OutputSchema)) > 0 {
				fmt.Fprintf(w, "      output_schema: %s\n", compactJSON(a.OutputSchema))
			}
		}
	}

	if strings.TrimSpace(m.Guide) != "" {
		guideHeader := m.GuidePath
		if guideHeader == "" {
			guideHeader = "/SKILL.md"
		}
		fmt.Fprintf(w, "\nGuide (%s):\n", guideHeader)
		fmt.Fprintln(w, strings.TrimRight(m.Guide, "\n"))
	}
}

func formatActionPolicy(a contract.ActionSpec) string {
	kind := "read"
	if strings.EqualFold(strings.TrimSpace(string(a.Access)), string(contract.ActionAccessOwner)) {
		switch a.NormalizedMethod() {
		case "GET", "HEAD", "OPTIONS":
			kind = "read"
		default:
			kind = "write"
		}
	} else if a.IsWrite() {
		kind = "write"
	}

	authPolicy := strings.ToLower(strings.TrimSpace(string(a.Auth)))
	if authPolicy == "" && a.RequiresOwner() {
		authPolicy = string(contract.ActionAuthOwner)
	}
	if authPolicy != "" {
		return fmt.Sprintf("%s, auth: %s", kind, authPolicy)
	}
	return kind
}

func compactJSON(raw []byte) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return strings.TrimSpace(string(raw))
	}
	return buf.String()
}

type queryFlags []string

func (q *queryFlags) String() string {
	return strings.Join(*q, "&")
}

func (q *queryFlags) Set(v string) error {
	*q = append(*q, v)
	return nil
}

type actionCallJSONOutput struct {
	Status      int             `json:"status"`
	ContentType string          `json:"content_type,omitempty"`
	Data        json.RawMessage `json:"data,omitempty"`
	Body        string          `json:"body,omitempty"`
}

func runCall(ctx context.Context, args []string, opts *globalOptions, ioCfg IO) error {
	fs := newSubcommandFlagSet("call", opts)

	var (
		dataFlag       string
		inputFlag      string
		contentType    string
		idempotencyKey string
		queries        queryFlags
	)
	fs.StringVar(&dataFlag, "data", "", "JSON request payload or @path/to/file (@- for stdin)")
	fs.StringVar(&inputFlag, "input", "", "alias for --data")
	fs.StringVar(&contentType, "content-type", "application/json", "request Content-Type header when sending a body")
	fs.StringVar(&idempotencyKey, "idempotency-key", "", "optional Idempotency-Key header")
	fs.Var(&queries, "query", "query parameter key=value (repeatable)")

	pos, err := parseSubcommandFlags(fs, args, opts, ioCfg, true)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return &usageError{msg: "usage: artifact-cli call [flags] <artifact-id-or-slug> <action-name>"}
	}
	artifactID := strings.TrimSpace(pos[0])
	actionName := strings.TrimSpace(pos[1])

	if dataFlag != "" && inputFlag != "" {
		return &usageError{msg: "specify only one of --data or --input"}
	}
	rawPayloadSpec := dataFlag
	if rawPayloadSpec == "" {
		rawPayloadSpec = inputFlag
	}

	payload, err := resolvePayloadInput(rawPayloadSpec, ioCfg.In)
	if err != nil {
		return err
	}

	queryVals := url.Values{}
	for _, entry := range queries {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return &usageError{msg: fmt.Sprintf("invalid --query %q: expected key=value", entry)}
		}
		queryVals.Add(strings.TrimSpace(k), v)
	}

	client := newAPIClient(*opts)
	resp, err := client.CallAction(ctx, artifactID, actionName, actionCallRequest{
		Query:          queryVals,
		Body:           payload,
		ContentType:    contentType,
		IdempotencyKey: idempotencyKey,
	})
	if err != nil {
		return err
	}

	trimmed := bytes.TrimSpace(resp.Body)
	if opts.jsonOut {
		out := actionCallJSONOutput{
			Status:      resp.Status,
			ContentType: resp.ContentType,
		}
		if len(trimmed) > 0 {
			if json.Valid(trimmed) {
				out.Data = json.RawMessage(trimmed)
			} else {
				out.Body = string(resp.Body)
			}
		}
		return writeJSONOut(ioCfg.Out, out)
	}

	if len(trimmed) == 0 {
		fmt.Fprintf(ioCfg.Out, "OK (HTTP %d)\n", resp.Status)
		return nil
	}
	if json.Valid(trimmed) {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, trimmed, "", "  "); err == nil {
			fmt.Fprintln(ioCfg.Out, pretty.String())
			return nil
		}
	}
	fmt.Fprintln(ioCfg.Out, strings.TrimRight(string(resp.Body), "\n"))
	return nil
}

func resolvePayloadInput(spec string, stdin io.Reader) ([]byte, error) {
	if spec == "" {
		return nil, nil
	}
	if strings.HasPrefix(spec, "@") {
		src := strings.TrimPrefix(spec, "@")
		if src == "-" {
			data, err := io.ReadAll(stdin)
			if err != nil {
				return nil, fmt.Errorf("read payload from stdin: %w", err)
			}
			return data, nil
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return nil, fmt.Errorf("read payload file %q: %w", src, err)
		}
		return data, nil
	}
	return []byte(spec), nil
}
