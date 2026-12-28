// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"context"
	"log/slog"
	"slices"
)

// pendingEnd is an ended trial that is not recorded in the database yet.
type pendingEnd struct {
	lic *enterpriseLicense
	// key was active when the trial expired.
	key string
	// unconfirmed is set when the stored key could not be read then, so a
	// renewal another instance stored may have been missed.
	unconfirmed bool
}

// recordEnd records the ended trial lic. When that fails it is kept for
// retryEnded and the error is returned.
func (h *Holder) recordEnd(ctx context.Context, db SettingsReadWriter, lic *enterpriseLicense) error {
	err := RecordEndedTrial(ctx, db, lic)
	if err != nil {
		h.addPending(&pendingEnd{lic: lic})
	}
	return err
}

// RecordReplacedTrial records the current license as ended when it is a trial
// that has run out and the stored key does not renew it, as another instance
// may have done. next is the license about to replace it; an issue of the same
// trial records nothing. It must be called from the persist function of
// Activate, before the stored key is overwritten. A failed write is tried again
// later; a failed read records nothing.
func (h *Holder) RecordReplacedTrial(ctx context.Context, db SettingsReadWriter, instanceID string, next License) error {
	ent, ok := h.Load().(*enterpriseLicense)
	if !ok || !ent.trial || ent.Valid() || ent.id == LicenseID(next) {
		return nil
	}
	renewed, _, err := storedSuccessor(ctx, db, instanceID, false, h.key)
	if err != nil || renewed != nil {
		return err
	}
	return h.recordEnd(ctx, db, ent)
}

func (h *Holder) addPending(p *pendingEnd) {
	h.pendingMu.Lock()
	defer h.pendingMu.Unlock()
	h.pending = append(h.pending, p)
}

// TrialEndPending reports whether lic is a trial that is known to have ended
// but could not be recorded yet, so CheckTrialNotEnded does not see it.
func (h *Holder) TrialEndPending(lic License) bool {
	id := LicenseID(lic)
	if id == "" || !IsTrial(lic) {
		return false
	}
	h.pendingMu.Lock()
	defer h.pendingMu.Unlock()
	return slices.ContainsFunc(h.pending, func(p *pendingEnd) bool { return !p.unconfirmed && p.lic.id == id })
}

// retryEnded records the ended trials that are still pending. An unconfirmed
// one is dropped when the stored key turns out to supersede the expired one.
func (h *Holder) retryEnded(ctx context.Context, db SettingsReadWriter, instanceID string, ignoreBinding bool, log *slog.Logger) {
	h.pendingMu.Lock()
	pending := slices.Clone(h.pending)
	h.pendingMu.Unlock()
	if db == nil || len(pending) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, syncReadTimeout)
	defer cancel()
	for _, p := range pending {
		var newer License
		var err error
		if p.unconfirmed {
			newer, _, err = storedSuccessor(ctx, db, instanceID, ignoreBinding, p.key)
		}
		if err == nil && newer == nil {
			err = RecordEndedTrial(ctx, db, p.lic)
		}
		if err != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "failed to persist ended trial, trying again later",
				slog.String("error", err.Error()))
			continue
		}
		h.pendingMu.Lock()
		h.pending = slices.DeleteFunc(h.pending, func(q *pendingEnd) bool { return q == p })
		h.pendingMu.Unlock()
	}
}
