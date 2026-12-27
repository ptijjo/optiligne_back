package networks

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/pkg/response"
)

func assignmentOffset(c *gin.Context) (int, bool) {
	offset, err := strconv.Atoi(
		c.DefaultQuery("offset", "0"),
	)

	if err != nil || offset < 0 || offset > 10000 {
		writeAssignmentError(
			c,
			assignments.ErrInvalidAssignment,
		)

		return 0, false
	}

	return offset, true
}

func (h *assignmentHandler) history(c *gin.Context) {
	offset, ok := assignmentOffset(c)
	if !ok {
		return
	}

	out, err := h.store.ListHistory(
		c.Request.Context(),
		c.Param("networkId"),
		c.Param("assignmentId"),
		offset,
	)

	if err != nil {
		writeAssignmentError(c, err)
		return
	}

	response.OK(c, out)
}

func (h *assignmentHandler) options(c *gin.Context) {
	offset, ok := assignmentOffset(c)
	if !ok {
		return
	}

	out, err := h.store.ListOptions(
		c.Request.Context(),
		c.Param("networkId"),
		offset,
	)

	if err != nil {
		writeAssignmentError(c, err)
		return
	}

	response.OK(c, out)
}
