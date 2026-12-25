package watcher

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/qooqapp/qooq/pkg/watcherclient"
)

// Deploy history: one row per finished deploy attempt of a target.
//
// The target row describes only the latest attempt and is overwritten by the
// next one, so "what happened before" had no answer. A row is written at the
// moment an attempt ends — success, failure, or a rollback — rather than
// reconstructed later from the target's state, which would merge attempts that
// happen close together and lose the ones that happen while nobody is looking.
//
// Not written for an attempt in progress: a caller shows that from the target
// itself (last_build_status=building). Not written for a failed *check* either
// (the remote could not be asked): nothing was attempted, and a remote that is
// down would otherwise fill the history with one row per poll.

// deployHistoryKeep is how many rows are kept per target. Older ones are
// deleted as new ones are written.
const deployHistoryKeep = 50

// Limits of GET /v1/targets/{name}/deploys.
const (
	deployHistoryDefaultLimit = 20
	deployHistoryMaxLimit     = deployHistoryKeep
)

// commitMessageMax is how much of a commit message is kept, in runes. The
// subject line is what a list shows; the rest is not worth storing 50 times.
const commitMessageMax = 200

// errorSummaryMax bounds the stored error summary, in runes.
const errorSummaryMax = 500

// actorMax bounds an actor display name, in runes.
const actorMax = 64

// Trigger values: what caused a deploy (DeployHistory.Trigger). The wire
// constants in pkg/watcherclient are the single source of truth.
const (
	triggerPoll     = watcherclient.DeployTriggerPoll
	triggerForce    = watcherclient.DeployTriggerForce
	triggerUpload   = watcherclient.DeployTriggerUpload
	triggerImage    = watcherclient.DeployTriggerImage
	triggerRollback = watcherclient.DeployTriggerRollback
	triggerBranch   = watcherclient.DeployTriggerBranch
	triggerInputs   = watcherclient.DeployTriggerInputs
	triggerDomain   = watcherclient.DeployTriggerDomain
	triggerStack    = watcherclient.DeployTriggerStack
	triggerManifest = watcherclient.DeployTriggerManifest
)

// DeployHistory is one finished deploy attempt.
type DeployHistory struct {
	ID         uint64 `gorm:"primaryKey;index:idx_deploy_history_target_id,priority:2,sort:desc"`
	TargetName string `gorm:"not null;index:idx_deploy_history_target_id,priority:1"`
	// Generation is the target's BuildGeneration for this attempt. A rollback
	// does not start a build, so its row carries the generation it rolled back
	// from.
	Generation    uint64     `gorm:"not null;default:0"`
	Trigger       string     `gorm:"not null;default:''"`
	Actor         string     `gorm:"not null;default:''"`
	Revision      string     `gorm:"not null;default:''"`
	CommitMessage string     `gorm:"not null;default:''"`
	CommitAuthor  string     `gorm:"not null;default:''"`
	Status        string     `gorm:"not null;default:''"`
	ErrorSummary  string     `gorm:"not null;default:''"`
	StartedAt     *time.Time ``
	FinishedAt    time.Time  ``
	ImageRef      string     `gorm:"not null;default:''"`
}

// TableName pins the table name; gorm would otherwise pluralise it.
func (DeployHistory) TableName() string { return "deploy_history" }

func (h *DeployHistory) toResponse() DeployRecord {
	return DeployRecord{
		ID:            h.ID,
		Target:        h.TargetName,
		Generation:    h.Generation,
		Trigger:       h.Trigger,
		Actor:         h.Actor,
		Revision:      h.Revision,
		CommitMessage: h.CommitMessage,
		CommitAuthor:  h.CommitAuthor,
		Status:        h.Status,
		ErrorSummary:  h.ErrorSummary,
		StartedAt:     h.StartedAt,
		FinishedAt:    h.FinishedAt,
		ImageRef:      h.ImageRef,
	}
}

// deployAttempt is what the history row needs about the attempt in progress
// that the target row does not hold. It lives on the in-memory Target from
// setBuilding to the outcome, which run in the same goroutine on the same
// pointer.
type deployAttempt struct {
	trigger       string
	actor         string
	commitMessage string
	commitAuthor  string
	imageRef      string
	// historyID is the row already written for this attempt, 0 for none. A
	// stack project can deploy and then fail its readiness wait; that turns
	// the same row into a failure instead of adding a second one.
	historyID uint64
}

// attemptOf returns t's attempt, creating one from the pending trigger when
// none was started in this process (a panic recovered on a re-read row).
func attemptOf(t *Target) *deployAttempt {
	if t.attempt == nil {
		trigger, actor := pendingTrigger(t)
		t.attempt = &deployAttempt{trigger: trigger, actor: actor}
	}
	return t.attempt
}

// pendingTrigger is what the next build of t is caused by.
//
// A recorded trigger only counts while it is still asking for something:
// force_rebuild is set, or (for an upload target) an upload is waiting.
// Anything else is the sweep finding a new revision by itself.
func pendingTrigger(t *Target) (trigger, actor string) {
	if t.BuildTrigger != "" && (t.ForceRebuild || t.DeployMode == DeployModeUpload) {
		return t.BuildTrigger, t.BuildActor
	}
	if t.ForceRebuild {
		return triggerForce, ""
	}
	return triggerPoll, ""
}

// forceRebuild adds to updates what asks the next sweep to rebuild t, and why.
// Every place that sets force_rebuild goes through here, so the history can
// say what caused the deploy.
func forceRebuild(updates map[string]any, trigger, actor string) map[string]any {
	updates["force_rebuild"] = true
	updates["build_trigger"] = trigger
	updates["build_actor"] = actor
	return updates
}

// clearTrigger adds to updates the reset of a consumed trigger. It goes with
// every write that clears force_rebuild.
func clearTrigger(t *Target, updates map[string]any) {
	t.BuildTrigger = ""
	t.BuildActor = ""
	updates["build_trigger"] = ""
	updates["build_actor"] = ""
}

// noteImage records which image (or artifact) this attempt deploys.
func noteImage(t *Target, ref string) {
	attemptOf(t).imageRef = ref
}

// recordDeploy writes (or, for an attempt already written, updates) the
// history row for t's current attempt. Best-effort: a deploy's outcome must
// not depend on whether its history could be written.
func (w *Watcher) recordDeploy(t *Target, status, errMsg string) {
	if w.db == nil {
		return
	}
	a := attemptOf(t)
	now := time.Now()
	summary := truncateRunes(sanitizeText(firstLine(errMsg), false), errorSummaryMax)
	if a.historyID != 0 {
		if err := w.db.Model(&DeployHistory{}).Where("id = ?", a.historyID).Updates(map[string]any{
			"status":        status,
			"error_summary": summary,
			"finished_at":   now,
		}).Error; err != nil {
			w.log.Warn("could not update deploy history", zap.String("target", t.Name), zap.Error(err))
		}
		return
	}
	row := DeployHistory{
		TargetName:    t.Name,
		Generation:    t.BuildGeneration,
		Trigger:       a.trigger,
		Actor:         a.actor,
		Revision:      t.LastBuildRevision,
		CommitMessage: a.commitMessage,
		CommitAuthor:  a.commitAuthor,
		Status:        status,
		ErrorSummary:  summary,
		FinishedAt:    now,
		ImageRef:      a.imageRef,
	}
	if !t.BuildStartedAt.IsZero() {
		started := t.BuildStartedAt
		row.StartedAt = &started
	}
	if err := w.insertDeployHistory(&row); err != nil {
		w.log.Warn("could not write deploy history", zap.String("target", t.Name), zap.Error(err))
		return
	}
	a.historyID = row.ID
}

// insertDeployHistory writes row and deletes that target's rows beyond the
// newest deployHistoryKeep.
func (w *Watcher) insertDeployHistory(row *DeployHistory) error {
	return w.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(row).Error; err != nil {
			return err
		}
		var cutoff []uint64
		if err := tx.Model(&DeployHistory{}).Where("target_name = ?", row.TargetName).
			Order("id DESC").Offset(deployHistoryKeep-1).Limit(1).Pluck("id", &cutoff).Error; err != nil {
			return err
		}
		if len(cutoff) == 0 {
			return nil
		}
		return tx.Where("target_name = ? AND id < ?", row.TargetName, cutoff[0]).Delete(&DeployHistory{}).Error
	})
}

// deleteTargetWithHistory deletes the named target and its history in one
// transaction, so rows of a deleted target can never be inherited by a later
// target of the same name.
func deleteTargetWithHistory(db *gorm.DB, name string) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := deleteTargetByName(tx, name); err != nil {
			return err
		}
		if err := deleteImportedComponents(tx, name); err != nil {
			return err
		}
		return deleteDeployHistory(tx, name)
	})
}

// deleteStackTargetsWithHistory deletes every target the stack owns and
// their history in one transaction.
func deleteStackTargetsWithHistory(db *gorm.DB, stack string) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var names []string
		if err := tx.Model(&Target{}).Where("stack_name = ?", stack).Pluck("name", &names).Error; err != nil {
			return err
		}
		if err := tx.Where("stack_name = ?", stack).Delete(&Target{}).Error; err != nil {
			return err
		}
		if err := deleteImportedComponents(tx, names...); err != nil {
			return err
		}
		return deleteDeployHistory(tx, names...)
	})
}

// deleteDeployHistory removes every history row of the named targets.
func deleteDeployHistory(db *gorm.DB, names ...string) error {
	if len(names) == 0 {
		return nil
	}
	return db.Where("target_name IN ?", names).Delete(&DeployHistory{}).Error
}

// listDeployHistory returns up to limit rows for target, newest first.
func listDeployHistory(db *gorm.DB, target string, limit int) ([]DeployHistory, error) {
	var rows []DeployHistory
	err := db.Where("target_name = ?", target).Order("id DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// clampDeployLimit maps ?limit= to the number of rows returned: absent,
// unparsable or non-positive is the default, anything over the maximum is the
// maximum.
func clampDeployLimit(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return deployHistoryDefaultLimit
	}
	if n > deployHistoryMaxLimit {
		return deployHistoryMaxLimit
	}
	return n
}

// handleListDeploys handles GET /v1/targets/:name/deploys?limit=.
func (w *Watcher) handleListDeploys(c *gin.Context) {
	t, err := getTargetByName(w.db, c.Param("name"))
	if err != nil {
		if errors.Is(err, ErrTargetNotFound) {
			respondErr(c, http.StatusNotFound, err)
			return
		}
		respondErr(c, http.StatusInternalServerError, err)
		return
	}
	rows, err := listDeployHistory(w.db, t.Name, clampDeployLimit(c.Query("limit")))
	if err != nil {
		respondErr(c, http.StatusInternalServerError, err)
		return
	}
	out := DeployHistoryResponse{Deploys: make([]DeployRecord, 0, len(rows))}
	for i := range rows {
		out.Deploys = append(out.Deploys, rows[i].toResponse())
	}
	c.JSON(http.StatusOK, out)
}

// sanitizeText makes text from outside (a repository's commit, a caller's
// actor, an error that quotes either) safe to store and show: invalid UTF-8
// removed, every control character removed — NUL, and the ESC that starts a
// terminal escape sequence, among them — except newline and tab when
// keepNewlines, and every format character (Cf, which includes the bidi
// overrides that make text display in an order other than the stored one).
// Surrounding space is trimmed. Postgres also refuses NUL and invalid UTF-8,
// so without this such a row would not be written at all.
func sanitizeText(s string, keepNewlines bool) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if keepNewlines && (r == '\n' || r == '\t') {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// sanitizeActor makes a caller-supplied display name safe to store and show:
// sanitizeText on one line, at most actorMax runes.
func sanitizeActor(s string) string {
	return strings.TrimSpace(truncateRunes(sanitizeText(s, false), actorMax))
}

// actorFrom is the request's ?actor=, sanitized. It is the caller's label,
// not an identity: the watcher has one token and no notion of who holds it.
// Who really did something is recorded where the person signed in.
func actorFrom(c *gin.Context) string {
	return sanitizeActor(c.Query("actor"))
}

// firstLine is s up to its first newline, trimmed.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// truncateRunes cuts s to at most n runes, marking a cut with "…" (which
// counts toward n).
func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == n-1 {
			if utf8.RuneCountInString(s[i:]) > 1 {
				return s[:i] + "…"
			}
			return s
		}
		count++
	}
	return s
}
