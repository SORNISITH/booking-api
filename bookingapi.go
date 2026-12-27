// Package bookingapi:
//
//	booking := bookingapi.New(bookingapi.Config{Router: r, Auth: auth, DB: db.DB, Dialect: string(db.Dialect), Admin: perms.Require("booking", "manage"), Staff: []string{"Sophea", "Dara"}})
//	err := booking.Init()
//	jobs.Every("remind", 10*time.Minute, booking.Remind)
//
// Routes: GET /api/booking/services  /api/booking/free  POST /api/booking  /api/booking/mine  /api/booking/admin/*
// Custom: Config{Hours: map[time.Weekday][]string{time.Monday: {"08:00-12:00", "13:00-17:00"}}, OnChange: tell, UI: bookingui.New(bookingui.Config{})}
package bookingapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	authapi "github.com/SORNISITH/auth-api"
	dbtable "github.com/SORNISITH/db-table"
	"github.com/gin-gonic/gin"
)

// Service [Public]: something to book.
type Service struct {
	ID      string `json:"id" db:"id,key,size=40"`
	Name    string `json:"name" db:"name,size=200"` // "Haircut"
	Minutes int64  `json:"minutes" db:"minutes"`    // 5 to 720, in steps of 5
	Cents   int64  `json:"cents" db:"cents"`        // 0 = no price shown; KHR: riel
	Staff   string `json:"staff" db:"staff"`        // "Sophea, Dara"; empty = everyone
	Hidden  bool   `json:"hidden" db:"is_hidden"`
}

// States of a booking.
const (
	Booked    = "booked"
	Done      = "done"
	Missed    = "missed"
	Cancelled = "cancelled"
)

// Booking [Public]: one appointment.
type Booking struct {
	ID       string `json:"id" db:"id,key,size=40"`
	UserID   string `json:"user_id" db:"user_id,size=191,index"` // empty = added by the shop
	Service  string `json:"service" db:"service,size=200"`       // the name of that day
	Cents    int64  `json:"cents" db:"cents"`
	Staff    string `json:"staff" db:"staff,size=100"`
	Name     string `json:"name" db:"name,size=100"`
	Phone    string `json:"phone" db:"phone,size=30"`
	Note     string `json:"note" db:"note,size=1000"`
	StartsAt int64  `json:"starts_at" db:"starts_at,index"` // milliseconds
	EndsAt   int64  `json:"ends_at" db:"ends_at"`
	Status   string `json:"status" db:"status,size=20"`
	Reminded bool   `json:"-" db:"reminded"`
}

// NewBooking [Public]: what a customer sends.
type NewBooking struct {
	Service  string `json:"service"` // ID
	Staff    string `json:"staff"`   // empty = anyone who is free
	StartsAt int64  `json:"starts_at"`
	Name     string `json:"name"`
	Phone    string `json:"phone"`
	Note     string `json:"note"`
	UserID   string `json:"-"`
}

// Time [Public]: a free time and who has it.
type Time struct {
	StartsAt int64    `json:"starts_at"`
	Staff    []string `json:"staff"`
}

// DayOff [Public]: a closed day.
type DayOff struct {
	Day   string `json:"day" db:"day,key,size=10"`      // "2026-12-25"
	Staff string `json:"staff" db:"staff,key,size=100"` // empty = everyone
}

// slot [Private]: 5 minutes of one person; the key makes a double booking impossible on every database.
type slot struct {
	Staff   string `db:"staff,key,size=100"`
	At      int64  `db:"at_five,key"`
	Booking string `db:"booking_id,size=40,index"`
}

const five = 5 * time.Minute

// Config [Public]: settings and dependencies.
type Config struct {
	Router       gin.IRouter                                      // r, or nil -> no routes
	Auth         authapi.Authenticator                            // required with Router
	DB           *sql.DB                                          // required
	Dialect      string                                           // "sqlite" (default) | "postgres" | "mysql"
	TablePrefix  string                                           // "nz_booking_" (default)
	Prefix       string                                           // "/api/booking" (default)
	Admin        gin.HandlerFunc                                  // perms.Require("booking", "manage"); nil -> no admin routes
	Staff        []string                                         // []string{"Sophea", "Dara"}; one shop without names (default)
	Hours        map[time.Weekday][]string                        // Monday to Saturday {"08:00-12:00", "13:00-17:00"} (default)
	Zone         *time.Location                                   // time.Local (default)
	Every        time.Duration                                    // 30 * time.Minute (default), a start time every ...
	Notice       time.Duration                                    // time.Hour (default), the first free time from now
	Days         int                                              // 60 (default), how far ahead
	CancelBefore time.Duration                                    // 2 * time.Hour (default), later only the shop cancels
	MaxOpen      int                                              // 3 (default), open bookings of one user
	OnChange     func(ctx context.Context, booking Booking)       // new, cancelled, done: send a message
	RemindBefore time.Duration                                    // 24 * time.Hour (default)
	OnRemind     func(ctx context.Context, booking Booking) error // notify.Send(...), for Remind; an error = again later
	UI           Frontend                                         // bookingui.New(bookingui.Config{})
	Logger       *slog.Logger                                     // slog.Default() (default)
}

// Frontend [Interface]: pages of the bookings.
type Frontend interface {
	Mount(router gin.IRouter, api string, staff []string, days int, zone string) error
}

// Module [Public]: services, free times and bookings.
type Module struct {
	config   Config
	hours    map[time.Weekday][][2]time.Duration
	services dbtable.Table[Service]
	bookings dbtable.Table[Booking]
	slots    dbtable.Table[slot]
	off      dbtable.Table[DayOff]
}

// Error [Public]: a message for the visitor.
type Error struct {
	Status  int // 400, 404 or 409
	Message string
}

// Error [Public]: returns the message.
func (e *Error) Error() string { return e.Message }

// New [Public]: creates the module.
func New(config Config) *Module {
	if config.Dialect == "" {
		config.Dialect = "sqlite"
	}
	if config.TablePrefix == "" {
		config.TablePrefix = "nz_booking_"
	}
	if config.Prefix == "" {
		config.Prefix = "/api/booking"
	}
	if len(config.Staff) == 0 {
		config.Staff = []string{""}
	}
	if config.Hours == nil {
		config.Hours = map[time.Weekday][]string{}
		for day := time.Monday; day <= time.Saturday; day++ {
			config.Hours[day] = []string{"08:00-12:00", "13:00-17:00"}
		}
	}
	if config.Zone == nil {
		config.Zone = time.Local
	}
	for value, fallback := range map[*time.Duration]time.Duration{&config.Every: 30 * time.Minute, &config.Notice: time.Hour, &config.CancelBefore: 2 * time.Hour, &config.RemindBefore: 24 * time.Hour} {
		if *value == 0 {
			*value = fallback
		}
	}
	if config.Days == 0 {
		config.Days = 60
	}
	if config.MaxOpen == 0 {
		config.MaxOpen = 3
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &Module{config: config, services: table[Service](config, "services"), bookings: table[Booking](config, "bookings"), slots: table[slot](config, "slots"), off: table[DayOff](config, "off")}
}

// table [Private]: returns one table of the module.
func table[T any](c Config, name string) dbtable.Table[T] {
	return dbtable.Table[T]{DB: c.DB, Dialect: c.Dialect, Name: c.TablePrefix + name}
}

// Init [Public]: checks the hours, creates the tables and mounts the routes.
func (m *Module) Init() error {
	c := m.config
	if c.DB == nil || c.Router != nil && c.Auth == nil {
		return errors.New("booking-api: DB is required, and Auth with Router")
	}
	if c.Every < five || c.Every%five != 0 {
		return errors.New("booking-api: Every must be in steps of 5 minutes")
	}
	m.hours = map[time.Weekday][][2]time.Duration{}
	for day, parts := range c.Hours {
		for _, part := range parts {
			from, to, ok := strings.Cut(part, "-")
			start, err1 := clock(from)
			end, err2 := clock(to)
			if !ok || err1 != nil || err2 != nil || end <= start {
				return fmt.Errorf("booking-api: Hours %q must look like 08:00-12:00, in steps of 5 minutes", part)
			}
			m.hours[day] = append(m.hours[day], [2]time.Duration{start, end})
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := errors.Join(m.services.Sync(ctx), m.bookings.Sync(ctx), m.slots.Sync(ctx), m.off.Sync(ctx)); err != nil {
		return fmt.Errorf("booking-api: %w", err)
	}
	if c.Router == nil {
		return nil
	}
	m.mount()
	if c.UI != nil {
		return c.UI.Mount(c.Router, c.Prefix, c.Staff, c.Days, c.Zone.String())
	}
	return nil
}

// clock [Private]: "08:30" -> 8.5 hours, "24:00" is the end of the day.
func clock(text string) (time.Duration, error) {
	h, m, _ := strings.Cut(strings.TrimSpace(text), ":")
	hour, err1 := strconv.Atoi(h)
	minute, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || hour < 0 || minute < 0 || minute > 59 || hour*60+minute > 24*60 || minute%5 != 0 {
		return 0, errors.New("not a time")
	}
	return time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute, nil
}

// names [Private]: "Sophea, Dara" -> the people who do a service.
func (m *Module) names(s Service) []string {
	var out []string
	for _, name := range strings.Split(s.Staff, ",") {
		if name = strings.TrimSpace(name); name != "" && slices.Contains(m.config.Staff, name) {
			out = append(out, name)
		}
	}
	if strings.TrimSpace(s.Staff) == "" {
		return m.config.Staff
	}
	return out
}

// Services [Public]: returns the services by name; hidden = also the hidden ones.
func (m *Module) Services(ctx context.Context, hidden bool) ([]Service, error) {
	return m.services.Find(ctx, "WHERE is_hidden = ? OR is_hidden = ? ORDER BY name, id LIMIT 500", false, hidden)
}

// SaveService [Public]: creates a service, or changes the one with the ID.
func (m *Module) SaveService(ctx context.Context, in Service) (Service, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 200 || in.Minutes < 5 || in.Minutes > 720 || in.Minutes%5 != 0 || in.Cents < 0 {
		return in, &Error{400, "a service needs a name and 5 to 720 minutes, in steps of 5"}
	}
	for _, name := range strings.Split(in.Staff, ",") {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(m.config.Staff, name) {
			return in, &Error{400, "nobody has this name: " + name}
		}
	}
	if in.ID == "" {
		in.ID = strings.ToLower(rand.Text())
		return in, m.services.Insert(ctx, in)
	}
	if _, err := m.service(ctx, in.ID); err != nil {
		return in, err
	}
	_, err := m.services.Exec(ctx, "UPDATE {t} SET name = ?, minutes = ?, cents = ?, staff = ?, is_hidden = ? WHERE id = ?", in.Name, in.Minutes, in.Cents, in.Staff, in.Hidden, in.ID)
	return in, err
}

// DeleteService [Public]: deletes a service, its bookings stay.
func (m *Module) DeleteService(ctx context.Context, id string) error {
	_, err := m.services.Exec(ctx, "DELETE FROM {t} WHERE id = ?", id)
	return err
}

// service [Private]: reads one service.
func (m *Module) service(ctx context.Context, id string) (Service, error) {
	found, err := m.services.Find(ctx, "WHERE id = ?", id)
	if err != nil {
		return Service{}, err
	}
	if len(found) == 0 {
		return Service{}, &Error{404, "this service does not exist"}
	}
	return found[0], nil
}

// Free [Public]: returns the free times of a day, "2026-12-25".
func (m *Module) Free(ctx context.Context, serviceID, day string) ([]Time, error) {
	s, err := m.service(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	if s.Hidden {
		return nil, &Error{404, "this service does not exist"}
	}
	return m.free(ctx, s, day, m.config.Notice)
}

// free [Private]: returns the free times of a service, from now + notice on.
func (m *Module) free(ctx context.Context, s Service, day string, notice time.Duration) ([]Time, error) {
	c := m.config
	date, err := time.ParseInLocation(time.DateOnly, day, c.Zone)
	if err != nil {
		return nil, &Error{400, "the day must look like 2026-12-25"}
	}
	now := time.Now()
	out := []Time{}
	if date.After(now.AddDate(0, 0, c.Days)) || date.AddDate(0, 0, 1).Before(now) {
		return out, nil
	}
	closed, err := m.off.Find(ctx, "WHERE day = ?", day)
	if err != nil {
		return nil, err
	}
	staff := slices.DeleteFunc(slices.Clone(m.names(s)), func(name string) bool {
		return slices.ContainsFunc(closed, func(d DayOff) bool { return d.Staff == "" || d.Staff == name })
	})
	used, err := m.slots.Find(ctx, "WHERE at_five >= ? AND at_five < ?", date.UnixMilli(), date.AddDate(0, 0, 1).UnixMilli())
	if err != nil {
		return nil, err
	}
	taken := map[slot]bool{}
	for _, one := range used {
		taken[slot{Staff: one.Staff, At: one.At}] = true
	}
	length := time.Duration(s.Minutes) * time.Minute
	for _, open := range m.hours[date.Weekday()] {
		for at := open[0]; at+length <= open[1]; at += c.Every {
			// time.Date and not Add, so a day with a clock change is right.
			start := time.Date(date.Year(), date.Month(), date.Day(), 0, int(at/time.Minute), 0, 0, c.Zone)
			if start.Before(now.Add(notice)) {
				continue
			}
			var who []string
			for _, name := range staff {
				if !slices.ContainsFunc(fives(name, start, length, ""), func(one slot) bool { return taken[one] }) {
					who = append(who, name)
				}
			}
			if len(who) > 0 {
				out = append(out, Time{start.UnixMilli(), who})
			}
		}
	}
	return out, nil
}

// fives [Private]: the 5 minute parts of a booking.
func fives(staff string, start time.Time, length time.Duration, id string) []slot {
	var out []slot
	for at := time.Duration(0); at < length; at += five {
		out = append(out, slot{staff, start.Add(at).UnixMilli(), id})
	}
	return out
}

// Book [Public]: books a free time.
func (m *Module) Book(ctx context.Context, in NewBooking) (Booking, error) {
	s, err := m.service(ctx, in.Service)
	if err != nil {
		return Booking{}, err
	}
	in.Name, in.Phone, in.Note = strings.TrimSpace(in.Name), strings.TrimSpace(in.Phone), strings.TrimSpace(in.Note)
	if in.Name == "" || in.Phone == "" || utf8.RuneCountInString(in.Name) > 100 || utf8.RuneCountInString(in.Phone) > 30 || utf8.RuneCountInString(in.Note) > 1000 {
		return Booking{}, &Error{400, "name and phone are required"}
	}
	notice := -m.config.Every // the shop also books people who are here now
	if in.UserID != "" {
		notice = m.config.Notice
		if s.Hidden {
			return Booking{}, &Error{404, "this service does not exist"}
		}
	}
	start := time.UnixMilli(in.StartsAt)
	times, err := m.free(ctx, s, start.In(m.config.Zone).Format(time.DateOnly), notice)
	if err != nil {
		return Booking{}, err
	}
	gone := &Error{409, "this time is not free, choose another one"}
	i := slices.IndexFunc(times, func(t Time) bool { return t.StartsAt == in.StartsAt })
	if i < 0 {
		return Booking{}, gone
	}
	length := time.Duration(s.Minutes) * time.Minute
	for _, name := range times[i].Staff {
		if in.Staff != "" && in.Staff != name {
			continue
		}
		b := Booking{ID: strings.ToLower(rand.Text()), UserID: in.UserID, Service: s.Name, Cents: s.Cents, Staff: name, Name: in.Name, Phone: in.Phone, Note: in.Note, StartsAt: in.StartsAt, EndsAt: start.Add(length).UnixMilli(), Status: Booked}
		parts := fives(name, start, length, b.ID)
		err := dbtable.Locked(ctx, m.config.DB, m.config.Dialect, m.bookings.Name+" "+in.UserID, func(tx dbtable.Conn) error {
			if in.UserID != "" {
				open, err := m.bookings.In(tx).Find(ctx, "WHERE user_id = ? AND status = ? AND ends_at > ? LIMIT ?", in.UserID, Booked, time.Now().UnixMilli(), m.config.MaxOpen)
				if err != nil {
					return err
				}
				if len(open) >= m.config.MaxOpen {
					return &Error{409, "you have too many open bookings"}
				}
			}
			for _, part := range parts {
				if err := m.slots.In(tx).Insert(ctx, part); err != nil {
					return err
				}
			}
			return m.bookings.In(tx).Insert(ctx, b)
		})
		if err == nil {
			m.changed(ctx, b)
			return b, nil
		}
		var refused *Error
		if errors.As(err, &refused) {
			return Booking{}, refused
		}
		// Somebody was faster, or the database has a problem?
		found, look := m.slots.Find(ctx, "WHERE staff = ? AND at_five >= ? AND at_five < ? LIMIT 1", name, b.StartsAt, b.EndsAt)
		if look != nil || len(found) == 0 {
			return Booking{}, err
		}
	}
	return Booking{}, gone
}

// changed [Private]: tells the app.
func (m *Module) changed(ctx context.Context, b Booking) {
	if m.config.OnChange != nil {
		m.config.OnChange(ctx, b)
	}
}

// Mine [Public]: returns the bookings of a user, newest first.
func (m *Module) Mine(ctx context.Context, userID string) ([]Booking, error) {
	return m.bookings.Find(ctx, "WHERE user_id = ? ORDER BY starts_at DESC, id LIMIT 100", userID)
}

// Bookings [Public]: returns all bookings that start in a time, 1000 at most.
func (m *Module) Bookings(ctx context.Context, from, to time.Time) ([]Booking, error) {
	return m.bookings.Find(ctx, "WHERE starts_at >= ? AND starts_at < ? ORDER BY starts_at, staff, id LIMIT 1000", from.UnixMilli(), to.UnixMilli())
}

// Cancel [Public]: a customer cancels an own booking.
func (m *Module) Cancel(ctx context.Context, id, userID string) (Booking, error) {
	b, err := m.booking(ctx, id)
	if err != nil {
		return b, err
	}
	if userID == "" || b.UserID != userID {
		return Booking{}, &Error{404, "this booking does not exist"}
	}
	if time.UnixMilli(b.StartsAt).Before(time.Now().Add(m.config.CancelBefore)) {
		return b, &Error{409, "it is too late to cancel here, call the shop"}
	}
	return m.SetStatus(ctx, id, Cancelled)
}

// booking [Private]: reads one booking.
func (m *Module) booking(ctx context.Context, id string) (Booking, error) {
	found, err := m.bookings.Find(ctx, "WHERE id = ?", id)
	if err != nil {
		return Booking{}, err
	}
	if len(found) == 0 {
		return Booking{}, &Error{404, "this booking does not exist"}
	}
	return found[0], nil
}

// SetStatus [Public]: the shop sets Done, Missed or Cancelled; Cancelled makes the time free again and is final.
func (m *Module) SetStatus(ctx context.Context, id, status string) (Booking, error) {
	if status != Booked && status != Done && status != Missed && status != Cancelled {
		return Booking{}, &Error{400, "unknown status"}
	}
	changed := int64(0)
	err := dbtable.Tx(ctx, m.config.DB, func(tx *sql.Tx) error {
		var err error
		changed, err = m.bookings.In(tx).Exec(ctx, "UPDATE {t} SET status = ? WHERE id = ? AND status <> ? AND status <> ?", status, id, Cancelled, status)
		if err != nil || changed == 0 || status != Cancelled {
			return err
		}
		_, err = m.slots.In(tx).Exec(ctx, "DELETE FROM {t} WHERE booking_id = ?", id)
		return err
	})
	if err != nil {
		return Booking{}, err
	}
	b, err := m.booking(ctx, id)
	switch {
	case err != nil:
		return b, err
	case changed > 0:
		m.changed(ctx, b)
	case b.Status != status:
		return b, &Error{409, "this booking is cancelled"}
	}
	return b, nil
}

// DaysOff [Public]: returns the closed days from today on.
func (m *Module) DaysOff(ctx context.Context) ([]DayOff, error) {
	return m.off.Find(ctx, "WHERE day >= ? ORDER BY day, staff LIMIT 1000", time.Now().In(m.config.Zone).Format(time.DateOnly))
}

// SetDayOff [Public]: closes a day, or opens it again; bookings of that day stay.
func (m *Module) SetDayOff(ctx context.Context, day DayOff, closed bool) error {
	if _, err := time.Parse(time.DateOnly, day.Day); err != nil || day.Staff != "" && !slices.Contains(m.config.Staff, day.Staff) {
		return &Error{400, "the day must look like 2026-12-25, and the name must exist"}
	}
	return dbtable.Tx(ctx, m.config.DB, func(tx *sql.Tx) error {
		if _, err := m.off.In(tx).Exec(ctx, "DELETE FROM {t} WHERE day = ? AND staff = ?", day.Day, day.Staff); err != nil || !closed {
			return err
		}
		return m.off.In(tx).Insert(ctx, day)
	})
}

// Remind [Public]: calls OnRemind once for every booking that starts soon; run it with job-api.
func (m *Module) Remind(ctx context.Context) error {
	if m.config.OnRemind == nil {
		return errors.New("booking-api: OnRemind is required")
	}
	now := time.Now()
	soon, err := m.bookings.Find(ctx, "WHERE starts_at > ? AND starts_at <= ? AND status = ? AND reminded = ? ORDER BY starts_at LIMIT 500", now.UnixMilli(), now.Add(m.config.RemindBefore).UnixMilli(), Booked, false)
	for _, b := range soon {
		n, e := m.bookings.Exec(ctx, "UPDATE {t} SET reminded = ? WHERE id = ? AND reminded = ?", true, b.ID, false)
		if e == nil && n == 1 {
			if e = m.config.OnRemind(ctx, b); e != nil { // again next time
				_, back := m.bookings.Exec(ctx, "UPDATE {t} SET reminded = ? WHERE id = ?", false, b.ID)
				e = errors.Join(e, back)
			}
		}
		err = errors.Join(err, e)
	}
	return err
}

// DeleteUser [Public]: cancels the open bookings of a user and deletes the name, phone and note from all.
func (m *Module) DeleteUser(ctx context.Context, userID string) error {
	if userID == "" {
		return nil
	}
	open, err := m.bookings.Find(ctx, "WHERE user_id = ? AND status = ? AND starts_at > ?", userID, Booked, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	for _, b := range open {
		if _, err := m.SetStatus(ctx, b.ID, Cancelled); err != nil {
			return err
		}
	}
	_, err = m.bookings.Exec(ctx, "UPDATE {t} SET user_id = '', name = '', phone = '', note = '' WHERE user_id = ?", userID)
	return err
}
