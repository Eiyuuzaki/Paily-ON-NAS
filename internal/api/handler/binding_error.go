package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// BindingError reports a parameter the generated wrappers could not bind, in
// the same shape as every other failure of this API: {"error": …}. The
// generated default answered {"msg": …}, a key the panel never reads, so a
// rejected page or limit showed up as an unnamed error.
func BindingError(c *gin.Context, err error, status int) {
	if status == 0 {
		status = http.StatusBadRequest
	}
	c.JSON(status, gin.H{"error": err.Error()})
}
