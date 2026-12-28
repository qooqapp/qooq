package watcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/qooqapp/qooq/pkg/client"
	"github.com/qooqapp/qooq/pkg/watcherclient"
)

// restore-imported: the step after `qooq-watcher migrate import`, which
// recreates an imported target's components on this node's qooqd from the
// specs the import stored, running the exact images the source ran. Nothing is
// cloned and nothing is built — the images were moved with the data — and no
// deploy is recorded, because nothing was deployed: the same version moved.
//
// It is an explicit action, so an operator's pause (deploy_paused, which
// every import sets) does not stop it; a quota hold does, as it stops every
// other deploy path.
//
// Idempotent, because whoever drives a migration may run a step twice:
//   - after a restore that finished, or a build and deploy of the target that
//     succeeded (retireImported), it answers 200 already_restored and does
//     nothing (RestoredAt tells that apart from a target never imported);
//   - after one that failed part way, the components it already created —
//     same namespace, name and image, and the qooqd id it recorded for that
//     row — are left exactly as they are and only the rest is created;
//   - one of those that is Failed with no container (the create was cut off
//     while qooqd was making it, leaving nothing to restart) is
//     removed and created again, and reported as created;
//   - a component it finds that it did not create (another id or another
//     image) is a 409, and nothing is touched.
//
// start=false creates the app stopped and the services running (each waited
// on until ready, as with start=true). That is the state a stopped target is
// in on the source: stopping a target stops only its app (stopComponentFor),
// so `qooq watch start` afterwards starts only the app and finds its services
// up. Services created stopped would leave the app to start against a
// database that is not running.
//
// A component left from an earlier partial run is not started by a later
// start=true call even if it is stopped: it is reported as it is. Starting
// things that were not just created is what `qooq watch start` is for, and
// keeping this step to "create what is missing" keeps a re-run harmless.

var (
	errNothingImported = errors.New("this target has no imported components waiting to be restored (it was not brought in by migrate import)")
	errRestoreConflict = errors.New("a component this restore would create already exists on qooqd and was not created by an earlier restore of this target")
)

func (w *Watcher) handleRestoreImported(c *gin.Context) {
	if c.ContentType() != "application/json" {
		respondErr(c, http.StatusUnsupportedMediaType, errors.New("Content-Type must be application/json"))
		return
	}
	var req watcherclient.RestoreImportedRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondDecodeErr(c, err)
		return
	}
	name := c.Param("name")
	unlock := w.lockTarget(name)
	defer unlock()
	release, ok := w.claimForRequest(c, name)
	if !ok {
		return
	}
	defer release()

	t, err := getTargetByName(w.db, name)
	if err != nil {
		if errors.Is(err, ErrTargetNotFound) {
			respondErr(c, http.StatusNotFound, err)
			return
		}
		respondErr(c, http.StatusInternalServerError, err)
		return
	}
	resp, status, err := w.restoreImported(c.Request.Context(), t, req.Start)
	if err != nil {
		respondErr(c, status, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// restoreImported does the work for a target whose fresh row the caller read
// under its lock. On error the status says which kind of failure it was.
func (w *Watcher) restoreImported(ctx context.Context, t *Target, start bool) (*watcherclient.RestoreImportedResponse, int, error) {
	if t.QuotaHold != "" {
		return nil, http.StatusConflict, errQuotaHold{t.QuotaHold}
	}
	// No "building" check: the caller holds this target's lock and claim,
	// which every build holds for its whole run, so no build of it is in
	// progress — and an imported row never says building (prepareImportedTarget).
	var rows []ImportedComponent
	if err := w.db.Where("target_name = ?", t.Name).Order("seq").Order("id").Find(&rows).Error; err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if len(rows) == 0 {
		if t.RestoredAt != nil {
			return &watcherclient.RestoreImportedResponse{Status: watcherclient.RestoreStatusAlreadyRestored}, http.StatusOK, nil
		}
		return nil, http.StatusConflict, errNothingImported
	}
	if w.client == nil {
		return nil, http.StatusServiceUnavailable, errNoDaemon
	}

	specs := make([]client.ComponentResponse, len(rows))
	for i, r := range rows {
		plain, err := decryptCredential(r.Spec, w.secretKey)
		if err != nil {
			return nil, http.StatusInternalServerError, fmt.Errorf("stored spec of %s/%s: %w", r.Namespace, r.Name, err)
		}
		if err := json.Unmarshal([]byte(plain), &specs[i]); err != nil {
			return nil, http.StatusInternalServerError, fmt.Errorf("stored spec of %s/%s: %w", r.Namespace, r.Name, err)
		}
	}

	// Decide everything before creating anything: a conflict found after the
	// services were started would leave half a restore behind.
	comps, err := w.client.ListComponents(ctx)
	if err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("list components: %w", err)
	}
	existing := make([]*client.ComponentResponse, len(rows))
	adopt := make([]bool, len(rows))
	var conflicts []string
	for i, r := range rows {
		for j := range comps {
			cc := &comps[j]
			if cc.Phase == "Removed" || cc.Namespace != r.Namespace || cc.Name != r.Name {
				continue
			}
			switch {
			case r.CreatedComponentID != "" && cc.ID == r.CreatedComponentID && cc.Image == r.Image:
				existing[i] = cc
			case r.CreatedComponentID == "" && r.CreateAttempted &&
				cc.Image == r.Image && cc.PreviousImage == specs[i].PreviousImage:
				// The create was sent and its answer lost (or recording it
				// failed): this is the component that call made. Recognised
				// only after an attempt was recorded and only when image and
				// previous image both match the stored spec, so something that
				// merely shares the name is still a conflict.
				existing[i] = cc
				adopt[i] = true
			default:
				conflicts = append(conflicts, fmt.Sprintf("%s/%s (id %s, image %s)", cc.Namespace, cc.Name, cc.ID, cc.Image))
			}
		}
	}
	if len(conflicts) > 0 {
		return nil, http.StatusConflict, fmt.Errorf("%w: %s", errRestoreConflict, strings.Join(conflicts, ", "))
	}

	resp := &watcherclient.RestoreImportedResponse{Status: watcherclient.RestoreStatusRestored}
	for i, r := range rows {
		out := watcherclient.RestoredComponent{Namespace: r.Namespace, Name: r.Name, Role: r.Role, Image: r.Image}
		if cur := existing[i]; cur != nil && cur.ContainerID == "" && cur.Phase == "Failed" {
			// Ours, but its create never got as far as a container (the
			// request was cut off while qooqd was creating it): leaving it
			// would report it present while it stays Failed forever. Failed
			// only: a Pending or Creating one is a create qooqd is still
			// working on (a slow pull after our caller gave up), and removing
			// it would pull the rug from under that call. Only
			// components recognised as ours get here — a conflict returned
			// above, before anything was touched.
			w.log.Info("recreating imported component left without a container",
				zap.String("target", t.Name), zap.String("component", r.Namespace+"/"+r.Name), zap.String("id", cur.ID))
			if err := w.client.RemoveComponent(ctx, cur.ID); err != nil && !client.IsNotFound(err) {
				return nil, http.StatusBadGateway, fmt.Errorf("remove %s/%s left without a container: %w", r.Namespace, r.Name, err)
			}
			// Forget the removed id, so a lost answer to the create below is
			// recognised by the attempt rule rather than taken for a conflict.
			if err := w.db.Model(&ImportedComponent{}).Where("id = ?", r.ID).
				Update("created_component_id", "").Error; err != nil {
				return nil, http.StatusInternalServerError, fmt.Errorf("record removed %s/%s: %w", r.Namespace, r.Name, err)
			}
			r.CreatedComponentID = ""
			existing[i] = nil
		}
		if cur := existing[i]; cur != nil {
			if adopt[i] {
				if err := w.db.Model(&ImportedComponent{}).Where("id = ?", r.ID).
					Update("created_component_id", cur.ID).Error; err != nil {
					return nil, http.StatusInternalServerError, fmt.Errorf("record created %s/%s: %w", r.Namespace, r.Name, err)
				}
			}
			out.ID, out.Action, out.Phase, out.DesiredState = cur.ID, watcherclient.RestoreActionAlreadyPresent, cur.Phase, cur.DesiredState
			resp.Components = append(resp.Components, out)
			continue
		}
		// Services always run; only the app follows start (see above).
		run := start || r.Role == roleService
		req, err := w.restoreRequest(ctx, specs[i], r.GroupName, run)
		if err != nil {
			return nil, http.StatusBadGateway, fmt.Errorf("%s/%s: %w", r.Namespace, r.Name, err)
		}
		w.log.Info("restoring imported component",
			zap.String("target", t.Name), zap.String("component", r.Namespace+"/"+r.Name),
			zap.String("image", r.Image), zap.Bool("start", run))
		if err := w.db.Model(&ImportedComponent{}).Where("id = ?", r.ID).
			Update("create_attempted", true).Error; err != nil {
			return nil, http.StatusInternalServerError, fmt.Errorf("record attempt %s/%s: %w", r.Namespace, r.Name, err)
		}
		comp, err := w.client.Deploy(ctx, req)
		if err != nil {
			status := http.StatusBadGateway
			if client.IsConflict(err) {
				status = http.StatusConflict
			}
			return nil, status, fmt.Errorf("create %s/%s: %w", r.Namespace, r.Name, err)
		}
		// Recorded at once, so a retry after a later failure knows this one
		// is ours.
		if err := w.db.Model(&ImportedComponent{}).Where("id = ?", r.ID).
			Update("created_component_id", comp.ID).Error; err != nil {
			return nil, http.StatusInternalServerError, fmt.Errorf("record created %s/%s: %w", r.Namespace, r.Name, err)
		}
		if r.Role == roleService {
			// The app connects to its services as it starts; the same wait the
			// pipeline does before deploying an app.
			if err := w.waitForComponentReady(ctx, comp.ID, r.Name); err != nil {
				return nil, http.StatusBadGateway, err
			}
		}
		if fresh, err := w.client.GetComponent(ctx, comp.ID); err == nil {
			comp = fresh
		}
		out.ID, out.Action, out.Phase, out.DesiredState = comp.ID, watcherclient.RestoreActionCreated, comp.Phase, comp.DesiredState
		resp.Components = append(resp.Components, out)
	}

	now := time.Now()
	err = w.db.Transaction(func(tx *gorm.DB) error {
		if err := deleteImportedComponents(tx, t.Name); err != nil {
			return err
		}
		return tx.Model(&Target{}).Where("id = ?", t.ID).Update("restored_at", now).Error
	})
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("components restored, but recording it failed (a retry finishes it): %w", err)
	}
	t.RestoredAt = &now
	return resp, http.StatusOK, nil
}

// restoreRequest turns a stored component back into a create request: the
// same spec, the same image, its previous image so rollback works here too,
// and stopped unless asked to start.
func (w *Watcher) restoreRequest(ctx context.Context, c client.ComponentResponse, groupName string, start bool) (client.DeployRequest, error) {
	req := client.DeployRequest{
		Namespace:     c.Namespace,
		Name:          c.Name,
		Image:         c.Image,
		Command:       c.Command,
		Env:           c.Env,
		Mounts:        c.Mounts,
		Network:       c.Network,
		RestartPolicy: c.RestartPolicy,
		CPULimit:      c.CPULimit,
		MemLimitBytes: c.MemLimitBytes,
		Domain:        c.Domain,
		Ingress:       c.Ingress,
		HealthCheck:   c.HealthCheck,
		PreviousImage: c.PreviousImage,
		// The address the env was resolved against on the source node, so a
		// component whose env still names it is reported stale here and
		// `qooq watch redeploy --stale-addr` picks it up.
		AdvertiseHost: c.AdvertiseHost,
	}
	// A port the source daemon chose itself (auto_assigned) goes back as
	// "auto" with the number it had as a preference: anything handed this
	// component's address keeps it when this node has it free, and when
	// another account's component already holds it here another is chosen
	// instead of failing with 409 forever. A pinned port is sent exactly as
	// it was — a conflict on it stays a conflict. A spec exported by an older
	// qooqd — or deployed by one before it recorded the flag — has none and
	// sends the number; if that fails with a port conflict, a later rebuild
	// still recovers, because a component that is not running gives up a
	// reused port another live component holds.
	for _, p := range c.Ports {
		ps := client.PortSpec{ContainerPort: p.ContainerPort, HostPort: p.HostPort, Protocol: p.Protocol}
		if p.AutoAssigned {
			ps.AutoHost = true
		}
		req.Ports = append(req.Ports, ps)
	}
	if !start {
		req.DesiredState = "stopped"
	}
	if groupName != "" {
		id, err := w.ensureGroup(ctx, groupName)
		if err != nil {
			return req, fmt.Errorf("group %s: %w", groupName, err)
		}
		req.GroupID = id
	}
	return req, nil
}

// restorePending reports which of the named targets still have imported
// components waiting. Best-effort: a failed read reports none, as with the
// other decorations on a listing.
func (w *Watcher) restorePending(names []string) map[string]bool {
	out := map[string]bool{}
	if w.db == nil || len(names) == 0 {
		return out
	}
	var pending []string
	if err := w.db.Model(&ImportedComponent{}).Where("target_name IN ?", names).
		Distinct("target_name").Pluck("target_name", &pending).Error; err != nil {
		w.log.Debug("could not read pending restores", zap.Error(err))
		return out
	}
	for _, n := range pending {
		out[n] = true
	}
	return out
}

func (w *Watcher) attachRestorePending(targets []TargetResponse) {
	names := make([]string, 0, len(targets))
	for _, t := range targets {
		names = append(names, t.Name)
	}
	pending := w.restorePending(names)
	for i := range targets {
		targets[i].RestorePending = pending[targets[i].Name]
	}
}

// retireImported is called after a build and deploy of t succeeded. That
// deploy put t's component on this node, which is what restoring the
// imported specs was for, so they are dropped and the target is marked
// restored: restore_pending stops saying true, and a later restore-imported
// answers already_restored instead of trying to create components older than
// the ones now running. A target that was never imported has no rows and is
// left alone, so restore-imported keeps answering 409 for it.
//
// Failure is only logged: the deploy happened, and the build must not read
// as failed because of bookkeeping that a later success retries.
func (w *Watcher) retireImported(t *Target) {
	now := time.Now()
	retired := false
	err := w.db.Transaction(func(tx *gorm.DB) error {
		res := tx.Where("target_name = ?", t.Name).Delete(&ImportedComponent{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		retired = true
		return tx.Model(&Target{}).Where("id = ?", t.ID).Update("restored_at", now).Error
	})
	if err != nil {
		w.log.Warn("could not clear the imported components of a target that has since deployed",
			zap.String("target", t.Name), zap.Error(err))
		return
	}
	if retired {
		t.RestoredAt = &now
	}
}
