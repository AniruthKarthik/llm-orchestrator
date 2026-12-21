package executor

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type cronField struct {
	vals []bool
	wild bool
}

type CronSchedule struct {
	min   cronField
	hour  cronField
	dom   cronField
	month cronField
	dow   cronField
}

func parseCronField(spec string, minVal, maxVal int, wrapSeven bool) (cronField, error) {
	f := cronField{vals: make([]bool, maxVal+1)}
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return f, fmt.Errorf("empty cron field")
	}
	if spec == "*" {
		f.wild = true
		for i := minVal; i <= maxVal; i++ {
			f.vals[i] = true
		}
		return f, nil
	}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		step := 1
		if rng, stStr, ok := strings.Cut(part, "/"); ok {
			st, err := strconv.Atoi(stStr)
			if err != nil || st <= 0 {
				return f, fmt.Errorf("invalid cron step %q", part)
			}
			step = st
			part = rng
		}
		var lo, hi int
		if part == "*" {
			lo, hi = minVal, maxVal
		} else if loStr, hiStr, ok := strings.Cut(part, "-"); ok {
			var err1, err2 error
			lo, err1 = strconv.Atoi(loStr)
			hi, err2 = strconv.Atoi(hiStr)
			if err1 != nil || err2 != nil || lo > hi {
				return f, fmt.Errorf("invalid cron range %q", part)
			}
		} else {
			n, err := strconv.Atoi(part)
			if err != nil {
				return f, fmt.Errorf("invalid cron value %q", part)
			}
			lo, hi = n, n
		}
		if wrapSeven && hi == 7 {
			hi = 6
			f.vals[0] = true
			if lo == 7 {
				lo = 0
			}
		}
		if lo < minVal || hi > maxVal {
			return f, fmt.Errorf("cron value %d..%d out of range %d..%d", lo, hi, minVal, maxVal)
		}
		for i := lo; i <= hi; i += step {
			f.vals[i] = true
		}
	}
	return f, nil
}

// ParseCron parses a standard 5-field cron expression (minute hour dom month dow).
func ParseCron(expr string) (CronSchedule, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return CronSchedule{}, fmt.Errorf("cron expression must have 5 fields (minute hour dom month dow)")
	}
	var c CronSchedule
	var err error
	if c.min, err = parseCronField(fields[0], 0, 59, false); err != nil {
		return c, err
	}
	if c.hour, err = parseCronField(fields[1], 0, 23, false); err != nil {
		return c, err
	}
	if c.dom, err = parseCronField(fields[2], 1, 31, false); err != nil {
		return c, err
	}
	if c.month, err = parseCronField(fields[3], 1, 12, false); err != nil {
		return c, err
	}
	if c.dow, err = parseCronField(fields[4], 0, 6, true); err != nil {
		return c, err
	}
	return c, nil
}

func (c CronSchedule) matchesDay(t time.Time) bool {
	domMatch := c.dom.vals[t.Day()]
	dowMatch := c.dow.vals[int(t.Weekday())]
	if !c.dom.wild && !c.dow.wild {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

// NextAfter computes the next wall-clock occurrence strictly after after in loc.
// Spring-forward nonexistent wall-clock times are skipped, and fall-back repeated
// wall-clock times match only once (the first instant).
func (c CronSchedule) NextAfter(after time.Time, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	cur := after.In(loc).Truncate(time.Minute).Add(time.Minute)
	endYear := cur.Year() + 5
	for cur.Year() <= endYear {
		if !c.month.vals[int(cur.Month())] {
			cur = time.Date(cur.Year(), cur.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !c.matchesDay(cur) {
			cur = time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		y, mo, d := cur.Date()
		h, m := cur.Hour(), cur.Minute()
		if !c.hour.vals[h] {
			nextH := -1
			for candH := h + 1; candH < 24; candH++ {
				if c.hour.vals[candH] {
					nextH = candH
					break
				}
			}
			if nextH < 0 {
				cur = time.Date(y, mo, d+1, 0, 0, 0, 0, loc)
				continue
			}
			cand := time.Date(y, mo, d, nextH, 0, 0, 0, loc)
			// Guard spring-forward gaps: Go may normalize nonexistent wall-clock hours
			// backward (e.g., 02:00 -> 01:00 EST); advance monotonically in UTC if so.
			if cand.After(cur) && cand.Hour() == nextH {
				cur = cand
			} else {
				cur = cur.Add(time.Hour)
			}
			continue
		}
		if !c.min.vals[m] {
			cur = cur.Add(time.Minute)
			continue
		}
		// Verify wall-clock minute exists in loc (skips spring-forward gaps) and is strictly after.
		cand := time.Date(y, mo, d, h, m, 0, 0, loc)
		if cand.Year() == y && cand.Month() == mo && cand.Day() == d && cand.Hour() == h && cand.Minute() == m && cand.After(after) {
			return cand.UTC(), nil
		}
		cur = cur.Add(time.Minute)
	}
	return time.Time{}, errors.New("no matching cron occurrence within 5 years")
}

// NextScheduleTime computes the next UTC trigger instant for a cron or interval schedule.
func NextScheduleTime(kind, cronExpr string, intervalSeconds int, timezone string, after time.Time) (time.Time, error) {
	if kind == "interval" {
		if intervalSeconds < 1 {
			return time.Time{}, errors.New("intervalSeconds must be >= 1")
		}
		return after.UTC().Add(time.Duration(intervalSeconds) * time.Second), nil
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return time.Time{}, err
	}
	cron, err := ParseCron(cronExpr)
	if err != nil {
		return time.Time{}, err
	}
	return cron.NextAfter(after, loc)
}

