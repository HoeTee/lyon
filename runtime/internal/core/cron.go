// Keep the five-field schedule semantics aligned with gateway/cron.go.
package core

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// A bit per accepted value, with Sunday represented by either 0 or 7.
func cronField(expr string, lo, hi int, names string) (uint64, error) {
	bad := errors.New("invalid cron field")
	value := func(s string) int {
		if names != "" {
			for i, name := range strings.Fields(names) {
				if strings.EqualFold(name, s) {
					return lo + i
				}
			}
		}
		n, err := strconv.ParseUint(s, 10, 8)
		if err != nil {
			return -1
		}
		return int(n)
	}
	var mask uint64
	for _, part := range strings.Split(expr, ",") {
		span, by, stepped := strings.Cut(part, "/")
		step := 1
		if stepped {
			n, err := strconv.ParseUint(by, 10, 8)
			if err != nil || n == 0 {
				return 0, bad
			}
			step = int(n)
		}
		a, b := lo, hi
		if span != "*" {
			first, last, ranged := strings.Cut(span, "-")
			a = value(first)
			if ranged {
				b = value(last)
			} else if !stepped {
				b = a
			}
		}
		if a < lo || a > hi || b < a || b > hi {
			return 0, bad
		}
		for n := a; n <= b; n += step {
			mask |= 1 << n
		}
	}
	return mask, nil
}

func nextFire(expr, zone string, now time.Time) (time.Time, error) {
	loc, err := time.LoadLocation(zone)
	if err != nil || zone == "" || zone == "Local" {
		return time.Time{}, errors.New("invalid IANA timezone")
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return time.Time{}, errors.New("five cron fields required")
	}
	var masks [5]uint64
	for i, bounds := range []struct {
		lo, hi int
		names  string
	}{{0, 59, ""}, {0, 23, ""}, {1, 31, ""}, {1, 12, "jan feb mar apr may jun jul aug sep oct nov dec"}, {0, 7, "sun mon tue wed thu fri sat"}} {
		masks[i], err = cronField(fields[i], bounds.lo, bounds.hi, bounds.names)
		if err != nil {
			return time.Time{}, err
		}
	}
	masks[4] |= masks[4] >> 7
	matches := func(i, n int) bool { return masks[i]&(1<<n) != 0 }
	// Eight years covers leap day across a non-leap century. Advance in absolute
	// minutes on eligible days so DST gaps and repeated wall times remain correct.
	end := now.AddDate(8, 0, 1)
	for t := now.In(loc).Truncate(time.Minute).Add(time.Minute); t.Before(end); {
		dom, dow := matches(2, t.Day()), matches(4, int(t.Weekday()))
		day := dom && dow
		if !strings.HasPrefix(fields[2], "*") && !strings.HasPrefix(fields[4], "*") {
			day = dom || dow
		}
		if !day || !matches(3, int(t.Month())) {
			t = t.Add(time.Duration(23-t.Hour())*time.Hour + time.Minute*time.Duration(60-t.Minute()))
			continue
		}
		if matches(1, t.Hour()) && matches(0, t.Minute()) {
			return t.UTC(), nil
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}, errors.New("cron expression never fires")
}
