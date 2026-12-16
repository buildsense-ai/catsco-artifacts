package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/scheduler"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
	"github.com/google/uuid"
)

// ValidationError indicates a user-fixable archive or manifest validation
// failure. Existing live Releases remain untouched.
type ValidationError struct {
	Message   string
	ReleaseID string
	BuildLog  string
}

func (e *ValidationError) Error() string {
	return e.Message
}

// RuntimeError indicates that starting or healthchecking a dynamic Release
// failed. Existing live Releases remain untouched.
type RuntimeError struct {
	Message   string
	ReleaseID string
	BuildLog  string
}

func (e *RuntimeError) Error() string {
	return e.Message
}

// SourceCommitter is an optional hook implemented by Ticket #3 (embedded Git)
// to mirror packaged deploy uploads into an Artifact's bare Git repository.
type SourceCommitter interface {
	CommitReleaseDir(ctx context.Context, artifactID, releaseDir, message string) (commitSHA string, err error)
}

// Config configures the Source & Release Pipeline.
type Config struct {
	Store              store.Store
	DataDir            string
	Driver             runtime.Driver
	Committer          SourceCommitter
	MaxArchiveBytes    int64
	DataQuotaBytes     int64
	PlatformAPIURL     string
	PlatformURLBuilder func(artifactID string) (apiURL, token string)
}

// Pipeline owns archive extraction, manifest validation, static/dynamic
// detection, immutable release storage, and atomic promotion.
type Pipeline struct {
	store              store.Store
	dataDir            string
	driver             runtime.Driver
	committer          SourceCommitter
	maxArchiveBytes    int64
	dataQuotaBytes     int64
	platformAPIURL     string
	platformURLBuilder func(artifactID string) (apiURL, token string)
}

// NewPipeline constructs a Pipeline.
func NewPipeline(cfg Config) *Pipeline {
	maxBytes := cfg.MaxArchiveBytes
	if maxBytes <= 0 {
		maxBytes = 64 << 20 // 64 MiB default
	}
	dataQuota := cfg.DataQuotaBytes
	if dataQuota <= 0 {
		dataQuota = 1 << 30 // 1 GiB default
	}
	return &Pipeline{
		store:              cfg.Store,
		dataDir:            cfg.DataDir,
		driver:             cfg.Driver,
		committer:          cfg.Committer,
		maxArchiveBytes:    maxBytes,
		dataQuotaBytes:     dataQuota,
		platformAPIURL:     strings.TrimSpace(cfg.PlatformAPIURL),
		platformURLBuilder: cfg.PlatformURLBuilder,
	}
}

// StartSpecForRelease builds the runtime.StartSpec needed to launch or
// rehydrate a persisted dynamic Release.
func (p *Pipeline) StartSpecForRelease(art contract.Artifact, rel contract.Release) (runtime.StartSpec, error) {
	manifest, err := contract.ParseManifest([]byte(rel.ManifestJSON))
	if err != nil {
		return runtime.StartSpec{}, fmt.Errorf("parse release manifest: %w", err)
	}
	dataDir := filepath.Join(p.dataDir, "volumes", art.ID)
	platformURL, platformToken := p.resolvePlatformAuth(art.ID)
	return runtime.StartSpec{
		ArtifactID:       art.ID,
		Slug:             art.Slug,
		ReleaseID:        rel.ID,
		SourceDir:        rel.StoragePath,
		DataDir:          dataDir,
		Manifest:         manifest,
		AlwaysOn:         art.AlwaysOn,
		PlatformAPIURL:   platformURL,
		PlatformAPIToken: platformToken,
	}, nil
}

// RehydrateRelease registers a single persisted dynamic Release in a sleeping
// state with the configured RuntimeDriver so subsequent ResolveEndpoint calls
// cold-wake it transparently.
func (p *Pipeline) RehydrateRelease(art contract.Artifact, rel contract.Release) error {
	if p.driver == nil || rel.Mode != contract.HostingModeDynamic {
		return nil
	}
	reg, ok := p.driver.(runtime.SleepingRegistrar)
	if !ok {
		return nil
	}
	spec, err := p.StartSpecForRelease(art, rel)
	if err != nil {
		return err
	}
	reg.RegisterSleeping(spec)
	return nil
}

// RehydrateDynamicReleases scans all live dynamic Artifacts in the store and
// registers their live Releases as sleeping instances with the RuntimeDriver so
// server restarts transparently cold-wake on the first incoming request or
// scheduled wakeup.
func (p *Pipeline) RehydrateDynamicReleases(ctx context.Context) error {
	if p.store == nil || p.driver == nil {
		return nil
	}
	reg, ok := p.driver.(runtime.SleepingRegistrar)
	if !ok {
		return nil
	}
	arts, err := p.store.ListArtifacts(ctx, store.ListFilter{})
	if err != nil {
		return err
	}
	for _, art := range arts {
		if art.Mode != contract.HostingModeDynamic || art.LiveReleaseID == "" {
			continue
		}
		rel, err := p.store.GetRelease(ctx, art.ID, art.LiveReleaseID)
		if err != nil || rel.Mode != contract.HostingModeDynamic || rel.Status != contract.ReleaseStatusLive {
			continue
		}
		spec, err := p.StartSpecForRelease(art, rel)
		if err != nil {
			continue
		}
		reg.RegisterSleeping(spec)
	}
	return nil
}

func (p *Pipeline) resolvePlatformAuth(artifactID string) (apiURL, token string) {
	if p.platformURLBuilder != nil {
		if u, t := p.platformURLBuilder(artifactID); strings.TrimSpace(u) != "" || strings.TrimSpace(t) != "" {
			return strings.TrimSpace(u), strings.TrimSpace(t)
		}
	}
	return p.platformAPIURL, ""
}

// DeployArchive unpacks an uploaded .tar.gz or .zip archive into an immutable
// Release directory, infers static vs. dynamic mode from artifact.json,
// validates requirements, optionally starts a dynamic runtime, and atomically
// promotes the Release on success.
func (p *Pipeline) DeployArchive(ctx context.Context, artifactID string, r io.Reader) (contract.Artifact, contract.Release, error) {
	art, err := p.store.GetArtifactByID(ctx, artifactID)
	if err != nil {
		return contract.Artifact{}, contract.Release{}, err
	}

	raw, err := io.ReadAll(io.LimitReader(r, p.maxArchiveBytes+1))
	if err != nil {
		return contract.Artifact{}, contract.Release{}, fmt.Errorf("read deploy archive: %w", err)
	}
	if int64(len(raw)) > p.maxArchiveBytes {
		return contract.Artifact{}, contract.Release{}, &ValidationError{
			Message: fmt.Sprintf("deploy archive exceeds maximum size of %d bytes", p.maxArchiveBytes),
		}
	}

	return p.runRelease(ctx, art, "", true, func(releaseDir string) error {
		return extractArchive(raw, releaseDir)
	})
}

// DeployCommit builds, validates, and promotes a new immutable Release from an
// existing Git commit extracted by extractFn into the Release directory.
func (p *Pipeline) DeployCommit(ctx context.Context, artifactID, commitSHA string, extractFn func(destDir string) error) (contract.Artifact, contract.Release, error) {
	art, err := p.store.GetArtifactByID(ctx, artifactID)
	if err != nil {
		return contract.Artifact{}, contract.Release{}, err
	}
	return p.runRelease(ctx, art, commitSHA, false, extractFn)
}

// DeploySource populates a Release directory via populateFn (for example from a
// starter template), validates/builds it, commits the source into bare Git when
// configured, and promotes the new immutable Release to live traffic.
func (p *Pipeline) DeploySource(ctx context.Context, artifactID string, populateFn func(destDir string) error) (contract.Artifact, contract.Release, error) {
	art, err := p.store.GetArtifactByID(ctx, artifactID)
	if err != nil {
		return contract.Artifact{}, contract.Release{}, err
	}
	return p.runRelease(ctx, art, "", true, populateFn)
}

func (p *Pipeline) runRelease(
	ctx context.Context,
	art contract.Artifact,
	commitSHA string,
	commitSource bool,
	extractFn func(destDir string) error,
) (contract.Artifact, contract.Release, error) {
	releaseID := "rel_" + uuid.NewString()
	releaseDir := filepath.Join(p.dataDir, "releases", art.ID, releaseID)

	rel, err := p.store.CreateRelease(ctx, contract.Release{
		ID:          releaseID,
		ArtifactID:  art.ID,
		CommitSHA:   commitSHA,
		Mode:        contract.HostingModeStatic,
		Status:      contract.ReleaseStatusBuilding,
		StoragePath: releaseDir,
	})
	if err != nil {
		return contract.Artifact{}, contract.Release{}, err
	}

	failValidation := func(msg string) (contract.Artifact, contract.Release, error) {
		rel.Status = contract.ReleaseStatusFailed
		rel.ErrorMessage = msg
		rel.BuildLog = appendLog(rel.BuildLog, "validation failed: "+msg)
		_ = p.store.UpdateRelease(ctx, rel)
		return contract.Artifact{}, rel, &ValidationError{
			Message:   msg,
			ReleaseID: rel.ID,
			BuildLog:  rel.BuildLog,
		}
	}

	if err := extractFn(releaseDir); err != nil {
		return failValidation(err.Error())
	}

	manifest, manifestRaw, err := loadManifest(releaseDir)
	if err != nil {
		return failValidation(err.Error())
	}
	for i, sched := range manifest.Schedules {
		if _, _, _, _, schedErr := scheduler.ValidateScheduleSpec(sched); schedErr != nil {
			label := strings.TrimSpace(sched.Name)
			if label == "" {
				label = fmt.Sprintf("#%d", i)
			}
			return failValidation(fmt.Sprintf("invalid schedule %q in artifact.json: %v", label, schedErr))
		}
	}
	rel.ManifestJSON = manifestRaw
	rel.Mode = manifest.Mode()

	switch rel.Mode {
	case contract.HostingModeStatic:
		indexPath := filepath.Join(releaseDir, "index.html")
		info, statErr := os.Stat(indexPath)
		if statErr != nil || info.IsDir() {
			return failValidation("invalid manifest: static Artifact requires index.html at the archive root when \"start\" is omitted in artifact.json; add index.html for a static Artifact or set \"start\" in artifact.json for a dynamic Artifact")
		}
		rel.BuildLog = appendLog(rel.BuildLog, "detected static Artifact (no start command, index.html verified)")

	case contract.HostingModeDynamic:
		if p.driver == nil {
			msg := "dynamic Artifact requires a configured RuntimeDriver, but none is enabled on this server"
			rel.Status = contract.ReleaseStatusFailed
			rel.ErrorMessage = msg
			rel.BuildLog = appendLog(rel.BuildLog, msg)
			_ = p.store.UpdateRelease(ctx, rel)
			return contract.Artifact{}, rel, &RuntimeError{
				Message:   msg,
				ReleaseID: rel.ID,
				BuildLog:  rel.BuildLog,
			}
		}

		dataDir := filepath.Join(p.dataDir, "volumes", art.ID)
		if err := p.ensureDataDirWithinQuota(dataDir); err != nil {
			rel.Status = contract.ReleaseStatusFailed
			rel.ErrorMessage = err.Error()
			rel.BuildLog = appendLog(rel.BuildLog, "data quota check failed: "+err.Error())
			_ = p.store.UpdateRelease(ctx, rel)
			return contract.Artifact{}, rel, &RuntimeError{
				Message:   err.Error(),
				ReleaseID: rel.ID,
				BuildLog:  rel.BuildLog,
			}
		}

		platformURL, platformToken := p.resolvePlatformAuth(art.ID)
		inst, startErr := p.driver.Start(ctx, runtime.StartSpec{
			ArtifactID:       art.ID,
			Slug:             art.Slug,
			ReleaseID:        rel.ID,
			SourceDir:        releaseDir,
			DataDir:          dataDir,
			Manifest:         manifest,
			AlwaysOn:         art.AlwaysOn,
			PlatformAPIURL:   platformURL,
			PlatformAPIToken: platformToken,
		})
		if inst.BuildLog != "" {
			rel.BuildLog = appendLog(rel.BuildLog, inst.BuildLog)
		}
		if startErr != nil {
			rel.Status = contract.ReleaseStatusFailed
			rel.ErrorMessage = startErr.Error()
			rel.BuildLog = appendLog(rel.BuildLog, "runtime start failed: "+startErr.Error())
			_ = p.store.UpdateRelease(ctx, rel)
			return contract.Artifact{}, rel, &RuntimeError{
				Message:   startErr.Error(),
				ReleaseID: rel.ID,
				BuildLog:  rel.BuildLog,
			}
		}
	}

	if commitSource && p.committer != nil {
		sha, commitErr := p.committer.CommitReleaseDir(ctx, art.ID, releaseDir, fmt.Sprintf("deploy release %d (%s)", rel.Version, rel.ID))
		if commitErr != nil {
			rel.Status = contract.ReleaseStatusFailed
			rel.ErrorMessage = commitErr.Error()
			rel.BuildLog = appendLog(rel.BuildLog, "git commit failed: "+commitErr.Error())
			_ = p.store.UpdateRelease(ctx, rel)
			return contract.Artifact{}, rel, commitErr
		}
		rel.CommitSHA = sha
	}

	if err := p.store.UpdateRelease(ctx, rel); err != nil {
		return contract.Artifact{}, rel, err
	}

	previousLiveID := art.LiveReleaseID
	updatedArt, liveRel, err := p.store.PromoteRelease(ctx, art.ID, rel.ID, rel.Mode)
	if err != nil {
		return contract.Artifact{}, rel, err
	}
	if p.driver != nil && previousLiveID != "" && previousLiveID != rel.ID {
		_ = p.driver.Stop(ctx, art.ID, previousLiveID)
	}
	return updatedArt, liveRel, nil
}

// Rollback atomically switches an Artifact's live traffic back to a chosen
// previous healthy Release (or the most recent superseded Release when
// targetReleaseID is empty). For dynamic Releases, the target container is
// restarted if needed while preserving the Artifact's persistent /data volume.
func (p *Pipeline) Rollback(ctx context.Context, artifactID, targetReleaseID string) (contract.Artifact, contract.Release, error) {
	art, err := p.store.GetArtifactByID(ctx, artifactID)
	if err != nil {
		return contract.Artifact{}, contract.Release{}, err
	}

	var target contract.Release
	targetReleaseID = strings.TrimSpace(targetReleaseID)
	if targetReleaseID != "" {
		target, err = p.store.GetRelease(ctx, art.ID, targetReleaseID)
		if err != nil {
			return contract.Artifact{}, contract.Release{}, err
		}
	} else {
		rels, err := p.store.ListReleases(ctx, art.ID)
		if err != nil {
			return contract.Artifact{}, contract.Release{}, err
		}
		var found bool
		for _, r := range rels {
			if r.ID != art.LiveReleaseID && r.Status == contract.ReleaseStatusSuperseded {
				target = r
				found = true
				break
			}
		}
		if !found {
			return contract.Artifact{}, contract.Release{}, &ValidationError{
				Message: "no previous healthy release available for rollback",
			}
		}
	}

	if target.Status != contract.ReleaseStatusSuperseded && target.Status != contract.ReleaseStatusLive {
		return contract.Artifact{}, target, &ValidationError{
			Message:   fmt.Sprintf("cannot roll back to release %s with status %q; only healthy releases can be restored", target.ID, target.Status),
			ReleaseID: target.ID,
		}
	}

	if target.StoragePath == "" {
		return contract.Artifact{}, target, &ValidationError{
			Message:   fmt.Sprintf("release %s snapshot is no longer available on disk", target.ID),
			ReleaseID: target.ID,
		}
	}
	if _, statErr := os.Stat(target.StoragePath); statErr != nil {
		return contract.Artifact{}, target, &ValidationError{
			Message:   fmt.Sprintf("release %s snapshot directory is missing: %v", target.ID, statErr),
			ReleaseID: target.ID,
		}
	}

	if target.Mode == contract.HostingModeDynamic {
		if p.driver == nil {
			return contract.Artifact{}, target, &RuntimeError{
				Message:   "dynamic Artifact requires a configured RuntimeDriver, but none is enabled on this server",
				ReleaseID: target.ID,
			}
		}
		if _, epErr := p.driver.ResolveEndpoint(ctx, art.ID, target.ID); epErr != nil {
			manifest, err := contract.ParseManifest([]byte(target.ManifestJSON))
			if err != nil {
				return contract.Artifact{}, target, &ValidationError{
					Message:   fmt.Sprintf("invalid manifest on target release %s: %v", target.ID, err),
					ReleaseID: target.ID,
				}
			}
			dataDir := filepath.Join(p.dataDir, "volumes", art.ID)
			if err := os.MkdirAll(dataDir, 0o755); err != nil {
				return contract.Artifact{}, target, fmt.Errorf("prepare persistent data dir: %w", err)
			}
			platformURL, platformToken := p.resolvePlatformAuth(art.ID)
			inst, startErr := p.driver.Start(ctx, runtime.StartSpec{
				ArtifactID:       art.ID,
				Slug:             art.Slug,
				ReleaseID:        target.ID,
				SourceDir:        target.StoragePath,
				DataDir:          dataDir,
				Manifest:         manifest,
				AlwaysOn:         art.AlwaysOn,
				PlatformAPIURL:   platformURL,
				PlatformAPIToken: platformToken,
			})
			if startErr != nil {
				return contract.Artifact{}, target, &RuntimeError{
					Message:   startErr.Error(),
					ReleaseID: target.ID,
					BuildLog:  inst.BuildLog,
				}
			}
		}
	}

	previousLiveID := art.LiveReleaseID
	updatedArt, liveRel, err := p.store.PromoteRelease(ctx, art.ID, target.ID, target.Mode)
	if err != nil {
		return contract.Artifact{}, target, err
	}
	if p.driver != nil && previousLiveID != "" && previousLiveID != target.ID {
		_ = p.driver.Stop(ctx, art.ID, previousLiveID)
	}
	return updatedArt, liveRel, nil
}

func loadManifest(releaseDir string) (contract.Manifest, string, error) {
	manifestPath := filepath.Join(releaseDir, "artifact.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return contract.Manifest{}, "", nil
		}
		return contract.Manifest{}, "", fmt.Errorf("read artifact.json: %w", err)
	}
	m, err := contract.ParseManifest(data)
	if err != nil {
		return contract.Manifest{}, "", err
	}
	return m, strings.TrimSpace(string(data)), nil
}

func appendLog(existing, line string) string {
	line = strings.TrimSpace(line)
	if line == "" {
		return existing
	}
	if existing == "" {
		return line
	}
	return existing + "\n" + line
}

func (p *Pipeline) ensureDataDirWithinQuota(dataDir string) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return fmt.Errorf("prepare persistent data dir: %w", err)
	}
	if p.dataQuotaBytes <= 0 {
		return nil
	}
	var total int64
	err := filepath.WalkDir(dataDir, func(_ string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		return fmt.Errorf("measure persistent data dir: %w", err)
	}
	if total > p.dataQuotaBytes {
		return fmt.Errorf("persistent /data quota exceeded (%d > %d bytes)", total, p.dataQuotaBytes)
	}
	return nil
}
