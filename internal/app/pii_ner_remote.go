// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package app

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
)

// nerEntitled returns the license check of a sidecar or remote helper. It
// reads the current license on every call, and a license reports no features
// once it expired, so neither an activation nor an expiry waits for a restart
// or a watcher.
func nerEntitled(holder *license.Holder) func() bool {
	return func() bool { return license.NERServiceEnabled(holder.Load()) }
}

// writableByOthers reports whether dir is an existing directory that its group
// or everyone can write to.
func writableByOthers(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir() && info.Mode().Perm()&0o022 != 0
}

// startRemotePIINER connects to a sidecar or remote NER helper and adds model
// detection to engine. It returns the service that stops the probing; the
// caller owns it. A helper that is unreachable, not ready or not licensed, and
// a missing license of VoidLLM, are no startup errors: requests that need
// detection are refused until both are in order. tune adjusts the connection
// options; tests use it to probe faster.
func startRemotePIINER(ctx context.Context, encKey []byte, cfg config.PIIConfig, holder *license.Holder, instanceID string, engine *pii.Engine, log *slog.Logger, tune ...func(*ner.RemoteOptions)) (*ner.Service, error) {
	n := cfg.NER
	modelSHA := n.ModelSHA256
	if modelSHA == "" {
		m, err := modelstore.LookupModel(n.Model)
		if err != nil {
			return nil, err
		}
		if err := m.CheckPublished(); err != nil {
			return nil, err
		}
		modelSHA = m.ModelSHA256
	}
	setup, err := newNERSetup(encKey, n)
	if err != nil {
		return nil, err
	}
	remote := ner.RemoteOptions{
		Socket:      n.Socket,
		URL:         n.URL,
		Token:       n.Token,
		CAFile:      n.CAFile,
		ModelSHA256: modelSHA,
		Labels:      n.Labels,
		MinScore:    n.MinScore,
		InstanceID:  instanceID,
		Entitled:    nerEntitled(holder),
	}
	for _, t := range tune {
		t(&remote)
	}
	svc, err := ner.NewRemoteService(remote, setup.options, log)
	if err != nil {
		if setup.cache != nil {
			setup.cache.Close()
		}
		return nil, err
	}
	setup.attach(engine, svc, n)
	if n.Mode == config.NERModeSidecar && writableByOthers(filepath.Dir(n.Socket)) {
		// No error: a volume shared by the containers of a pod is like this.
		log.LogAttrs(ctx, slog.LevelWarn,
			"pii ner socket directory is writable by other users; whoever listens on the socket receives the texts and the token")
	}
	model := slog.String("model", n.Model)
	if n.Model == "" {
		model = slog.String("model_sha256", modelSHA)
	}
	log.LogAttrs(ctx, slog.LevelInfo, "pii ner detection enabled (beta)",
		slog.String("mode", n.Mode),
		model,
		slog.Int("labels", len(n.Labels)),
		slog.Bool("cache", n.Cache.IsEnabled()),
		slog.Int("never_mask", len(n.NeverMask)),
		slog.Bool("context_rule", n.ContextRuleEnabled()),
	)
	return svc, nil
}
