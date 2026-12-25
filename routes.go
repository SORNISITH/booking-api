package bookingapi

import (
	"errors"
	"net/http"
	"time"

	guardapi "github.com/SORNISITH/guard-api"
	"github.com/gin-gonic/gin"
)

// mount [Private]: adds the routes.
func (m *Module) mount() {
	c := m.config
	r := c.Router.Group(c.Prefix)
	r.GET("/services", m.handleServices)
	r.GET("/free", guardapi.Limit(120, 60), m.handleFree)
	user := r.Group("", c.Auth.RequireAuth())
	user.POST("", guardapi.Limit(10, 10), m.handleBook)
	user.GET("/mine", m.handleMine)
	user.POST("/:id/cancel", m.handleCancel)
	if c.Admin == nil {
		return
	}
	admin := user.Group("/admin", c.Admin)
	admin.GET("/bookings", m.handleBookings)
	admin.POST("/bookings", m.handleAdd)
	admin.GET("/free", m.handleFreeNow)
	admin.PUT("/bookings/:id", m.handleStatus)
	admin.GET("/services", m.handleAllServices)
	admin.POST("/services", m.handleSaveService)
	admin.DELETE("/services/:id", m.handleDeleteService)
	admin.GET("/off", m.handleDaysOff)
	admin.PUT("/off", m.handleOff(true))
	admin.DELETE("/off", m.handleOff(false))
}

// answer [Private]: writes the value, or the error.
func (m *Module) answer(c *gin.Context, value any, err error) {
	c.Header("Cache-Control", "no-store")
	var refused *Error
	switch {
	case errors.As(err, &refused):
		c.JSON(refused.Status, gin.H{"error": refused.Message})
	case err != nil:
		m.config.Logger.Error("booking-api: "+c.Request.Method+" "+c.FullPath(), "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "something went wrong, try again"})
	case value == nil:
		c.Status(http.StatusNoContent)
	default:
		c.JSON(http.StatusOK, value)
	}
}

// body [Private]: reads the JSON body, or answers 400.
func body(c *gin.Context, into any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	if err := c.ShouldBindJSON(into); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON body"})
		return false
	}
	return true
}

// userID [Private]: returns the signed-in user.
func (m *Module) userID(c *gin.Context) string {
	user, _ := m.config.Auth.CurrentUser(c)
	return user.ID
}

// handleServices [Route]: GET /api/booking/services
func (m *Module) handleServices(c *gin.Context) {
	all, err := m.Services(c.Request.Context(), false)
	m.answer(c, all, err)
}

// handleFree [Route]: GET /api/booking/free?service=ID&day=2026-12-25
func (m *Module) handleFree(c *gin.Context) {
	times, err := m.Free(c.Request.Context(), c.Query("service"), c.Query("day"))
	m.answer(c, times, err)
}

// handleFreeNow [Route]: GET /api/booking/admin/free?service=ID&day=2026-12-25
func (m *Module) handleFreeNow(c *gin.Context) {
	s, err := m.service(c.Request.Context(), c.Query("service"))
	var times []Time
	if err == nil {
		times, err = m.free(c.Request.Context(), s, c.Query("day"), -m.config.Every)
	}
	m.answer(c, times, err)
}

// handleBook [Route]: POST /api/booking
func (m *Module) handleBook(c *gin.Context) {
	in := NewBooking{}
	if !body(c, &in) {
		return
	}
	if in.UserID = m.userID(c); in.UserID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"authenticated": false})
		return
	}
	b, err := m.Book(c.Request.Context(), in)
	m.answer(c, b, err)
}

// handleMine [Route]: GET /api/booking/mine
func (m *Module) handleMine(c *gin.Context) {
	all, err := m.Mine(c.Request.Context(), m.userID(c))
	m.answer(c, all, err)
}

// handleCancel [Route]: POST /api/booking/:id/cancel
func (m *Module) handleCancel(c *gin.Context) {
	b, err := m.Cancel(c.Request.Context(), c.Param("id"), m.userID(c))
	m.answer(c, b, err)
}

// handleBookings [Route]: GET /api/booking/admin/bookings?day=2026-12-25
func (m *Module) handleBookings(c *gin.Context) {
	day, err := time.ParseInLocation(time.DateOnly, c.Query("day"), m.config.Zone)
	if err != nil {
		m.answer(c, nil, &Error{400, "the day must look like 2026-12-25"})
		return
	}
	all, err := m.Bookings(c.Request.Context(), day, day.AddDate(0, 0, 1))
	m.answer(c, all, err)
}

// handleAdd [Route]: POST /api/booking/admin/bookings
func (m *Module) handleAdd(c *gin.Context) {
	in := NewBooking{}
	if body(c, &in) {
		b, err := m.Book(c.Request.Context(), in)
		m.answer(c, b, err)
	}
}

// handleStatus [Route]: PUT /api/booking/admin/bookings/:id
func (m *Module) handleStatus(c *gin.Context) {
	var in struct{ Status string }
	if body(c, &in) {
		b, err := m.SetStatus(c.Request.Context(), c.Param("id"), in.Status)
		m.answer(c, b, err)
	}
}

// handleAllServices [Route]: GET /api/booking/admin/services
func (m *Module) handleAllServices(c *gin.Context) {
	all, err := m.Services(c.Request.Context(), true)
	m.answer(c, all, err)
}

// handleSaveService [Route]: POST /api/booking/admin/services
func (m *Module) handleSaveService(c *gin.Context) {
	var in Service
	if body(c, &in) {
		s, err := m.SaveService(c.Request.Context(), in)
		m.answer(c, s, err)
	}
}

// handleDeleteService [Route]: DELETE /api/booking/admin/services/:id
func (m *Module) handleDeleteService(c *gin.Context) {
	m.answer(c, nil, m.DeleteService(c.Request.Context(), c.Param("id")))
}

// handleDaysOff [Route]: GET /api/booking/admin/off
func (m *Module) handleDaysOff(c *gin.Context) {
	all, err := m.DaysOff(c.Request.Context())
	m.answer(c, all, err)
}

// handleOff [Route]: PUT DELETE /api/booking/admin/off
func (m *Module) handleOff(closed bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var in DayOff
		if body(c, &in) {
			m.answer(c, nil, m.SetDayOff(c.Request.Context(), in, closed))
		}
	}
}
