package management

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/quotahistory"
)

// GetQuotaHistory returns the quota samples every panel client has recorded.
func (h *Handler) GetQuotaHistory(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"history": quotahistory.Default().Snapshot()})
}

// PostQuotaHistory merges a client's quota samples and returns the full history.
func (h *Handler) PostQuotaHistory(c *gin.Context) {
	var req struct {
		Samples quotahistory.History `json:"samples"`
	}
	if errBind := c.ShouldBindJSON(&req); errBind != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"history": quotahistory.Default().Merge(req.Samples)})
}
