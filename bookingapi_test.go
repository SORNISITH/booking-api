package bookingapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	authapi "github.com/SORNISITH/auth-api"
	dbconnector "github.com/SORNISITH/db-connector"
	"github.com/gin-gonic/gin"
)

type testAuth struct{}

func (testAuth) CurrentUser(c *gin.Context) (authapi.User, bool) {
	id := c.GetHeader("X-User")
	return authapi.User{ID: id}, id != ""
}

func (testAuth) InjectUser() gin.HandlerFunc { return func(*gin.Context) {} }

func (a testAuth) RequireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, ok := a.CurrentUser(c); !ok {
			c.AbortWithStatus(http.StatusUnauthorized)
		}
	}
}

func call(t *testing.T, r http.Handler, user, method, path, body string, status int, into any) string {
	t.Helper()
	q := httptest.NewRequest(method, path, strings.NewReader(body))
	q.Header.Set("X-User", user)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, q)
	if w.Code != status {
		t.Fatalf("%s %s %s: %d, want %d: %s", user, method, path, w.Code, status, w.Body)
	}
	if into != nil {
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatal(err, w.Body)
		}
	}
	return w.Body.String()
}

func TestBooking(t *testing.T) {
	gin.SetMode(gin.TestMode)
	eachDatabase(t, []string{"services", "bookings", "slots", "off"}, func(t *testing.T, db *sql.DB, dialect, table string) {
		ctx, r := t.Context(), gin.New()
		zone := time.FixedZone("ICT", 7*3600)
		var news []string
		reminded := 0
		config := Config{Router: r, Auth: testAuth{}, DB: db, Dialect: dialect, TablePrefix: table, Admin: onlyBoss, Zone: zone, Staff: []string{"Sophea", "Dara"}, RemindBefore: 90 * 24 * time.Hour,
			Hours:    map[time.Weekday][]string{0: {"08:00-10:00"}, 1: {"08:00-10:00"}, 2: {"08:00-10:00"}, 3: {"08:00-10:00"}, 4: {"08:00-10:00"}, 5: {"08:00-10:00"}, 6: {"08:00-10:00"}},
			OnChange: func(_ context.Context, b Booking) { news = append(news, b.Status) },
			OnRemind: func(context.Context, Booking) error {
				if reminded++; reminded == 1 {
					return errors.New("no connection")
				}
				return nil
			}}
		m := New(config)
		if err := m.Init(); err != nil {
			t.Fatal(err)
		}
		refused := func(err error, want string) {
			t.Helper()
			var e *Error
			if !errors.As(err, &e) || !strings.Contains(e.Message, want) {
				t.Errorf("%v, want %q", err, want)
			}
		}
		day := time.Now().In(zone).AddDate(0, 0, 3).Format(time.DateOnly)
		var cut, color Service
		call(t, r, "ann", "POST", "/api/booking/admin/services", `{"name":"Haircut","minutes":45}`, 403, nil)
		call(t, r, "boss", "POST", "/api/booking/admin/services", `{"name":"Haircut","minutes":45,"cents":500}`, 200, &cut)
		call(t, r, "boss", "POST", "/api/booking/admin/services", `{"name":"Color","minutes":90,"staff":"Dara"}`, 200, &color)
		call(t, r, "boss", "POST", "/api/booking/admin/services", `{"name":"Color","minutes":90,"staff":"Nobody"}`, 400, nil)
		free := func(id string) string {
			t.Helper()
			var times []Time
			call(t, r, "", "GET", "/api/booking/free?service="+id+"&day="+day, "", 200, &times)
			var out []string
			for _, one := range times {
				out = append(out, time.UnixMilli(one.StartsAt).In(zone).Format("15:04")+" "+strings.Join(one.Staff, "+"))
			}
			return strings.Join(out, ", ")
		}
		if got := free(cut.ID); got != "08:00 Sophea+Dara, 08:30 Sophea+Dara, 09:00 Sophea+Dara" {
			t.Error(got)
		}
		if got := free(color.ID); got != "08:00 Dara, 08:30 Dara" {
			t.Error(got)
		}
		at := func(clock string) int64 {
			one, err := time.ParseInLocation("2006-01-02 15:04", day+" "+clock, zone)
			if err != nil {
				t.Fatal(err)
			}
			return one.UnixMilli()
		}

		// Ten people want 08:30, two get it.
		var all sync.WaitGroup
		var mu sync.Mutex
		var got []Booking
		m.config.OnChange = nil
		for i := range 10 {
			all.Go(func() {
				b, err := m.Book(ctx, NewBooking{Service: cut.ID, StartsAt: at("08:30"), Name: "A", Phone: "012", UserID: fmt.Sprint("user", i)})
				if err == nil {
					mu.Lock()
					got = append(got, b)
					mu.Unlock()
				} else if refused := new(Error); !errors.As(err, &refused) {
					t.Error(err)
				}
			})
		}
		all.Wait()
		m.config.OnChange = config.OnChange
		if len(got) != 2 || got[0].Staff == got[1].Staff {
			t.Fatalf("%+v", got)
		}
		if left := free(cut.ID); left != "" { // 08:00-08:45 and 09:00-09:45 touch 08:30-09:15
			t.Error(left)
		}
		call(t, r, got[0].UserID, "POST", "/api/booking/"+got[1].ID+"/cancel", "", 404, nil)
		call(t, r, got[0].UserID, "POST", "/api/booking/"+got[0].ID+"/cancel", "", 200, nil)
		if left := free(cut.ID); left != "08:00 "+got[0].Staff+", 08:30 "+got[0].Staff+", 09:00 "+got[0].Staff {
			t.Error(left)
		}
		_, err := m.SetStatus(ctx, got[0].ID, Done)
		refused(err, "cancelled")

		call(t, r, "ann", "POST", "/api/booking", fmt.Sprintf(`{"service":%q,"starts_at":%d,"name":"Ann","phone":"012","staff":%q}`, cut.ID, at("09:00"), got[1].Staff), 409, nil)
		call(t, r, "ann", "POST", "/api/booking", fmt.Sprintf(`{"service":%q,"starts_at":%d,"name":"Ann","phone":"012"}`, cut.ID, at("08:10")), 409, nil)
		call(t, r, "ann", "POST", "/api/booking", fmt.Sprintf(`{"service":%q,"starts_at":%d,"name":"Ann","phone":""}`, cut.ID, at("09:00")), 400, nil)
		call(t, r, "ann", "POST", "/api/booking", fmt.Sprintf(`{"service":%q,"starts_at":%d,"name":"Ann","phone":"012"}`, cut.ID, at("09:00")), 200, nil)
		call(t, r, "", "POST", "/api/booking", "{}", 401, nil)
		var list []Booking
		if call(t, r, "boss", "GET", "/api/booking/admin/bookings?day="+day, "", 200, &list); len(list) != 3 {
			t.Errorf("%+v", list)
		}
		if call(t, r, "ann", "GET", "/api/booking/mine", "", 200, &list); len(list) != 1 || list[0].Cents != 500 {
			t.Errorf("%+v", list)
		}
		m.config.CancelBefore = 90 * 24 * time.Hour
		_, err = m.Cancel(ctx, list[0].ID, "ann")
		refused(err, "too late")

		if err := m.Remind(ctx); err == nil {
			t.Error("a failed message is lost")
		}
		for range 2 {
			if err := m.Remind(ctx); err != nil {
				t.Error(err)
			}
		}
		if reminded != 3 { // one failed, then two bookings once
			t.Error(reminded)
		}

		if err := m.DeleteUser(ctx, "ann"); err != nil {
			t.Fatal(err)
		}
		if b, err := m.booking(ctx, list[0].ID); err != nil || b.Name+b.Phone+b.UserID != "" || b.Status != Cancelled {
			t.Errorf("%+v %v", b, err)
		}
		if text := strings.Join(news, " "); text != "cancelled booked cancelled" {
			t.Error(text)
		}
		call(t, r, "boss", "PUT", "/api/booking/admin/off", `{"day":"`+day+`","staff":"Dara"}`, 204, nil)
		if left := free(color.ID); left != "" {
			t.Error(left)
		}
		call(t, r, "boss", "DELETE", "/api/booking/admin/off", `{"day":"`+day+`","staff":"Dara"}`, 204, nil)
		call(t, r, "boss", "PUT", "/api/booking/admin/off", `{"day":"`+day+`"}`, 204, nil)
		if left := free(cut.ID); left != "" {
			t.Error(left)
		}
		for _, wrong := range []Config{{DB: db, Dialect: dialect, Every: time.Minute}, {DB: db, Dialect: dialect, Hours: map[time.Weekday][]string{1: {"12:00-08:00"}}}, {DB: db, Dialect: dialect, Hours: map[time.Weekday][]string{1: {"8"}}}} {
			if New(wrong).Init() == nil {
				t.Error("accepted: ", wrong)
			}
		}
	})
}

func onlyBoss(c *gin.Context) {
	if c.GetHeader("X-User") != "boss" {
		c.AbortWithStatus(http.StatusForbidden)
	}
}

func eachDatabase(t *testing.T, names []string, test func(t *testing.T, db *sql.DB, dialect, table string)) {
	for name, dsn := range map[string]string{
		"sqlite":   filepath.Join(t.TempDir(), "test.db"),
		"postgres": env("DB_TEST_POSTGRES_DSN", "postgres://nzshare:nzshare@127.0.0.1:5432/nzshare?sslmode=disable"),
		"mysql":    env("DB_TEST_MYSQL_DSN", "nzshare:nzshare@tcp(127.0.0.1:3306)/nzshare?parseTime=true"),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			db, err := dbconnector.Open(ctx, dbconnector.Config{Dialect: dbconnector.Dialect(name), DSN: dsn})
			if err != nil {
				if name == "sqlite" {
					t.Fatal(err)
				}
				t.Skip("no server: ", err)
			}
			table := fmt.Sprintf("nz_test_%d", time.Now().UnixNano()%1e10)
			t.Cleanup(func() {
				for _, name := range names {
					if _, err := db.DB.Exec("DROP TABLE IF EXISTS " + table + name); err != nil {
						t.Error(err)
					}
				}
				db.Close()
			})
			test(t, db.DB, name, table)
		})
	}
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func TestWalkIn(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "walk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hours := map[time.Weekday][]string{}
	for day := range 7 {
		hours[time.Weekday(day)] = []string{"00:00-24:00"}
	}
	m := New(Config{DB: db, Hours: hours, Zone: time.UTC})
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	s, err := m.SaveService(t.Context(), Service{Name: "Cut", Minutes: 30})
	if err != nil {
		t.Fatal(err)
	}
	in := NewBooking{Service: s.ID, Name: "Eve", Phone: "1", StartsAt: time.Now().Truncate(30 * time.Minute).UnixMilli(), UserID: "eve"}
	if _, err := m.Book(t.Context(), in); err == nil {
		t.Error("a customer booked without notice")
	}
	in.UserID = ""
	if _, err := m.Book(t.Context(), in); err != nil {
		t.Error("the shop cannot book a person who is here: ", err)
	}
	in.StartsAt -= 30 * 60_000
	if _, err := m.Book(t.Context(), in); err == nil {
		t.Error("booked a time that is over")
	}
}
