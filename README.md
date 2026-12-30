# booking-api: Appointments for a salon, clinic or repair shop

**[Example](https://sornisith.github.io/example/booking-api)**

Customers choose a service, a day and a free time. The shop has opening hours, staff, days off and reminders. Two people can never get the same time, the database refuses it.

## Configuration

```go
booking := bookingapi.New(bookingapi.Config{
	Router: r, Auth: auth, DB: db.DB, Dialect: string(db.Dialect), Admin: perms.Require("booking", "manage"),
	Staff: []string{"Sophea", "Dara"}, UI: bookingui.New(bookingui.Config{Title: "Sok Salon"}),
})
err := booking.Init()
_, err = booking.SaveService(ctx, bookingapi.Service{Name: "Haircut", Minutes: 30, Cents: 500})
```

### Config

| Field | Type | Default |
| --- | --- | --- |
| `DB` | `*sql.DB` | required |
| `Router` | `gin.IRouter` | none = no routes |
| `Auth` | `authapi.Authenticator` | required with `Router` |
| `Admin` | `gin.HandlerFunc` | none = no admin routes |
| `Staff` | `[]string` | one place without names |
| `Hours` | `map[time.Weekday][]string` | Monday to Saturday `"08:00-12:00"`, `"13:00-17:00"` |
| `Zone` | `*time.Location` | `time.Local` |
| `Every` | `time.Duration` | `30 * time.Minute` between start times |
| `Notice` | `time.Duration` | `time.Hour` before the first free time; the shop itself can book at once |
| `Days` | `int` | `60` days ahead |
| `CancelBefore` | `time.Duration` | `2 * time.Hour`, later only the shop cancels |
| `MaxOpen` | `int` | `3` open bookings of one user |
| `OnChange` | `func(ctx, b Booking)` | none; new, cancelled, done |
| `RemindBefore` | `time.Duration` | `24 * time.Hour` |
| `OnRemind` | `func(ctx, b Booking) error` | none; an error = again later |
| `UI` | `bookingapi.Frontend` | none; `bookingui.New(...)` |
| `Dialect` | `string` | `"sqlite"`, `"postgres"`, `"mysql"` |
| `TablePrefix` | `string` | `"nz_booking_"` |
| `Prefix` | `string` | `"/api/booking"` |
| `Logger` | `*slog.Logger` | `slog.Default()` |

## Custom

```go
bookingapi.Config{
	Hours: map[time.Weekday][]string{time.Saturday: {"09:00-20:00"}, time.Sunday: {"09:00-20:00"}},
	OnRemind: func(ctx context.Context, b bookingapi.Booking) error {
		return notify.Send(ctx, "user:"+b.UserID, notifyapi.Note{Title: "Tomorrow: " + b.Service, Link: "/booking"})
	},
}
jobs.Every("remind", 10*time.Minute, booking.Remind)
authapi.Config{OnDelete: func(ctx context.Context, u authapi.User) error { return booking.DeleteUser(ctx, u.ID) }}
```

## API

- `bookingapi.New(config Config) *Module`, `(m *Module) Init() error`
- `Services(ctx, hidden) ([]Service, error)`, `SaveService(ctx, Service) (Service, error)`, `DeleteService(ctx, id) error`
- `Free(ctx, serviceID, day) ([]Time, error)`, `Book(ctx, NewBooking) (Booking, error)`, `Cancel(ctx, id, userID) (Booking, error)`, `Mine(ctx, userID) ([]Booking, error)`
- `Bookings(ctx, from, to) ([]Booking, error)`, `SetStatus(ctx, id, status) (Booking, error)`: `Done`, `Missed`, `Cancelled`
- `DaysOff(ctx) ([]DayOff, error)`, `SetDayOff(ctx, DayOff, closed) error`, `Remind(ctx) error`, `DeleteUser(ctx, userID) error`
- `bookingapi.Frontend` interface: `Mount(router, api, staff, days, zone) error`

## Endpoints

| Method | Path | Returns |
| --- | --- | --- |
| `GET` | `/api/booking/services` | services |
| `GET` | `/api/booking/free?service=&day=2026-12-25` | free times and who has them |
| `POST` | `/api/booking` `{"service": "", "starts_at": 0, "staff": "", "name": "", "phone": "", "note": ""}` | booking; `409` the time is gone |
| `GET` | `/api/booking/mine` | own bookings |
| `POST` | `/api/booking/:id/cancel` | booking; `409` too late |
| `GET` `POST` | `/api/booking/admin/bookings?day=2026-12-25` | plan of the shop / booking by phone |
| `GET` | `/api/booking/admin/free?service=&day=2026-12-25` | free times for the shop, without `Notice` |
| `PUT` | `/api/booking/admin/bookings/:id` `{"status": "done"}` | changed booking |
| `GET` `POST` `DELETE` | `/api/booking/admin/services[/:id]` | services |
| `GET` `PUT` `DELETE` | `/api/booking/admin/off` `{"day": "2026-12-25", "staff": ""}` | days off / closed / open again |

## Limits

- Times are in steps of 5 minutes. A booking cannot go past closing time.
- A day off does not cancel bookings that exist already.
- No payment inside: use `pay-api` or `khqr-api` in `OnChange`.
- Cancelled is final: book a new time.
