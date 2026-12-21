package connectors

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"sandman/client"
)

// nextRunAtFor computes the next scheduled slot for a declaration at now.
// Interval and @every schedules add their duration; five-field UTC cron
// schedules find the next matching minute (bounded to one year ahead).
func nextRunAtFor(decl client.Connector, now time.Time) string {
	if decl.Schedule == nil {
		return ""
	}
	switch decl.Schedule.Mode {
	case "interval":
		d, err := time.ParseDuration(decl.Schedule.Interval)
		if err != nil || d <= 0 {
			return ""
		}
		return now.UTC().Add(d).Format(time.RFC3339Nano)
	case "cron":
		expr := strings.TrimSpace(decl.Schedule.Cron)
		if strings.HasPrefix(expr, "@every ") {
			d, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(expr, "@every ")))
			if err != nil || d <= 0 {
				return ""
			}
			return now.UTC().Add(d).Format(time.RFC3339Nano)
		}
		fields := strings.Fields(expr)
		if len(fields) != 5 {
			return ""
		}
		spec, err := parseCronSpec(fields)
		if err != nil {
			return ""
		}
		t := now.UTC().Truncate(time.Minute).Add(time.Minute)
		limit := t.Add(366 * 24 * time.Hour)
		for !t.After(limit) {
			if spec.matches(t) {
				return t.Format(time.RFC3339Nano)
			}
			t = t.Add(time.Minute)
		}
	}
	return ""
}

type cronField struct {
	any    bool
	values map[int]bool
}

func parseCronField(raw string, min, max int) (cronField, error) {
	f := cronField{values: map[int]bool{}}
	if raw == "*" {
		f.any = true
		for v := min; v <= max; v++ {
			f.values[v] = true
		}
		return f, nil
	}
	for _, part := range strings.Split(raw, ",") {
		if part == "" {
			return f, fmt.Errorf("empty cron field component")
		}
		step := 1
		base := part
		if i := strings.IndexByte(part, '/'); i >= 0 {
			base = part[:i]
			n, err := strconv.Atoi(part[i+1:])
			if err != nil || n <= 0 {
				return f, fmt.Errorf("invalid cron step %q", part)
			}
			step = n
		}
		lo, hi := min, max
		if base != "*" {
			if i := strings.IndexByte(base, '-'); i >= 0 {
				a, err1 := strconv.Atoi(base[:i])
				b, err2 := strconv.Atoi(base[i+1:])
				if err1 != nil || err2 != nil || a < min || b > max || a > b {
					return f, fmt.Errorf("invalid cron range %q", part)
				}
				lo, hi = a, b
			} else {
				n, err := strconv.Atoi(base)
				if err != nil || n < min || n > max {
					return f, fmt.Errorf("invalid cron value %q", part)
				}
				lo, hi = n, n
			}
		}
		for v := lo; v <= hi; v += step {
			f.values[v] = true
		}
	}
	return f, nil
}

type cronSpec struct {
	minute, hour, dom, month, dow cronField
	domAny, dowAny                bool
}

func parseCronSpec(fields []string) (*cronSpec, error) {
	minute, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return nil, err
	}
	hour, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return nil, err
	}
	dom, err := parseCronField(fields[2], 1, 31)
	if err != nil {
		return nil, err
	}
	month, err := parseCronField(fields[3], 1, 12)
	if err != nil {
		return nil, err
	}
	dow, err := parseCronField(fields[4], 0, 7)
	if err != nil {
		return nil, err
	}
	if dow.values[7] {
		dow.values[0] = true
	}
	return &cronSpec{minute: minute, hour: hour, dom: dom, month: month, dow: dow, domAny: fields[2] == "*", dowAny: fields[4] == "*"}, nil
}

func (s *cronSpec) matches(t time.Time) bool {
	if !s.minute.values[t.Minute()] || !s.hour.values[t.Hour()] || !s.month.values[int(t.Month())] {
		return false
	}
	domOK := s.dom.values[t.Day()]
	dowOK := s.dow.values[int(t.Weekday())]
	if !s.domAny && !s.dowAny {
		return domOK || dowOK
	}
	return domOK && dowOK
}
