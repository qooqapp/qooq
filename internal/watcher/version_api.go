package watcher

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/qooqapp/qooq/internal/version"
	"github.com/qooqapp/qooq/pkg/watcherclient"
)

// handleVersion reports which build of the watcher is answering: the same
// values `qooq-watcher -version` prints. Something that drives several
// watchers needs this to refuse one that is too old for what it is about to
// ask of it. A build without injected values says "dev".
func (w *Watcher) handleVersion(c *gin.Context) {
	c.JSON(http.StatusOK, watcherclient.VersionResponse{
		Version: version.Version,
		Commit:  version.ShortCommit(),
	})
}
