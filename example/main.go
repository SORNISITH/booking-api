// Demo of booking-api: go run ./example, then open http://127.0.0.1:8116
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"html/template"
	"log"
	"net/http"
	"time"

	authapi "github.com/SORNISITH/auth-api"
	bookingapi "github.com/SORNISITH/booking-api"
	themeui "github.com/SORNISITH/theme-ui"
	"github.com/gin-gonic/gin"
	_ "modernc.org/sqlite"
)

//go:embed index.html
var pageText string

var page = template.Must(template.New("page").Parse(pageText))

// demoAuth [Private]: everyone is the user "demo", never use it in a real app.
type demoAuth struct{}

// CurrentUser [Private]: the demo user.
func (demoAuth) CurrentUser(*gin.Context) (authapi.User, bool) {
	return authapi.User{ID: "demo", Email: "demo@example.com", Username: "demo"}, true
}

// InjectUser [Private]: does nothing.
func (demoAuth) InjectUser() gin.HandlerFunc { return func(*gin.Context) {} }

// RequireAuth [Private]: lets everyone pass.
func (demoAuth) RequireAuth() gin.HandlerFunc { return func(*gin.Context) {} }

// check [Private]: stops the demo on a setup error.
func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	db, err := sql.Open("sqlite", ":memory:")
	check(err)
	db.SetMaxOpenConns(1)
	r := gin.New()
	check(themeui.New(themeui.Config{Router: r, Pick: func(c *gin.Context) themeui.Theme {
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		return theme
	}}).Init())
	r.GET("/", func(c *gin.Context) {
		if name, set := c.GetQuery("theme"); set {
			if theme, ok := themeui.Find(name); ok {
				c.SetCookie("theme", theme.Name, 0, "/", "", false, true)
			} else {
				c.SetCookie("theme", "", -1, "/", "", false, true)
			}
			c.Redirect(http.StatusSeeOther, "/")
			return
		}
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		c.Header("Content-Type", "text/html; charset=utf-8")
		if err := page.Execute(c.Writer, gin.H{"Themes": themeui.Themes, "Theme": theme}); err != nil {
			log.Print(err)
		}
	})
	hours := map[time.Weekday][]string{}
	for day := time.Sunday; day <= time.Saturday; day++ {
		hours[day] = []string{"08:00-17:00"}
	}
	zone := time.UTC
	booking := bookingapi.New(bookingapi.Config{
		Router: r, Auth: demoAuth{}, DB: db, Dialect: "sqlite", Admin: func(*gin.Context) {},
		Staff: []string{"Sophea", "Dara"}, Zone: zone, Hours: hours, Notice: time.Hour,
	})
	check(booking.Init())
	ctx := context.Background()
	haircut, err := booking.SaveService(ctx, bookingapi.Service{Name: "Haircut", Minutes: 30, Cents: 500})
	check(err)
	_, err = booking.SaveService(ctx, bookingapi.Service{Name: "Color", Minutes: 60, Cents: 1500, Staff: "Dara"})
	check(err)
	day := time.Now().In(zone).AddDate(0, 0, 1)
	at := time.Date(day.Year(), day.Month(), day.Day(), 9, 0, 0, 0, zone)
	_, err = booking.Book(ctx, bookingapi.NewBooking{Service: haircut.ID, StartsAt: at.UnixMilli(), Staff: "Sophea", Name: "Demo User", Phone: "012 345 678", UserID: "demo"})
	check(err)
	check(r.Run("127.0.0.1:8116"))
}
