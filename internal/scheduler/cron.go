package scheduler

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

// CronSchedule is a parsed standard 5-field cron expression:
// minute (0-59), hour (0-23), day-of-month (1-31), month (1-12), day-of-week (0-7; 0 and 7 are Sunday).
type CronSchedule struct {
	minute      uint64
	hour        uint32
	dom         uint32
	domWildcard bool
	month       uint16
	dow         uint8
	dowWildcard bool
}

var cronDescriptors = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

// ParseCron parses a standard 5-field cron expression (or @hourly/@daily/@weekly/@monthly descriptor).
func ParseCron(expr string) (CronSchedule, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return CronSchedule{}, errors.New("cron expression must not be empty")
	}
	if expanded, ok := cronDescriptors[strings.ToLower(trimmed)]; ok {
		trimmed = expanded
	}

	fields := strings.Fields(trimmed)
	if len(fields) != 5 {
		return CronSchedule{}, fmt.Errorf("invalid cron expression %q: expected 5 fields (minute hour dom month dow)", expr)
	}

	minMask, _, err := parseField(fields[0], 0, 59, false)
	if err != nil {
		return CronSchedule{}, fmt.Errorf("invalid cron minute field %q: %w", fields[0], err)
	}
	hourMask, _, err := parseField(fields[1], 0, 23, false)
	if err != nil {
		return CronSchedule{}, fmt.Errorf("invalid cron hour field %q: %w", fields[1], err)
	}
	domMask, domWild, err := parseField(fields[2], 1, 31, false)
	if err != nil {
		return CronSchedule{}, fmt.Errorf("invalid cron day-of-month field %q: %w", fields[2], err)
	}
	monthMask, _, err := parseField(fields[3], 1, 12, false)
	if err != nil {
		return CronSchedule{}, fmt.Errorf("invalid cron month field %q: %w", fields[3], err)
	}
	dowMask, dowWild, err := parseField(fields[4], 0, 7, true)
	if err != nil {
		return CronSchedule{}, fmt.Errorf("invalid cron day-of-week field %q: %w", fields[4], err)
	}

	return CronSchedule{
		minute:      minMask,
		hour:        uint32(hourMask),
		dom:         uint32(domMask),
		domWildcard: domWild,
		month:       uint16(monthMask),
		dow:         uint8(dowMask),
		dowWildcard: dowWild,
	}, nil
}

// Matches reports whether timestamp t falls on this cron schedule (evaluated at
// minute granularity in t's location).
func (c CronSchedule) Matches(t time.Time) bool {
	if (c.minute & (uint64(1) << uint(t.Minute()))) == 0 {
		return false
	}
	if (c.hour & (uint32(1) << uint(t.Hour()))) == 0 {
		return false
	}
	if (c.month & (uint16(1) << uint(t.Month()))) == 0 {
		return false
	}

	domMatch := (c.dom & (uint32(1) << uint(t.Day()))) != 0
	dowMatch := (c.dow & (uint8(1) << uint(t.Weekday()))) != 0

	// Standard Vixie cron semantics: when both DOM and DOW are restricted,
	// matching either one triggers the schedule.
	switch {
	case c.domWildcard && c.dowWildcard:
		return true
	case c.domWildcard:
		return dowMatch
	case c.dowWildcard:
		return domMatch
	default:
		return domMatch || dowMatch
	}
}

func parseField(field string, minVal, maxVal int, isDOW bool) (uint64, bool, error) {
	if field == "*" {
		var mask uint64
		for v := minVal; v <= maxVal; v++ {
			bit := v
			if isDOW && bit == 7 {
				bit = 0
			}
			mask |= uint64(1) << uint(bit)
		}
		return mask, true, nil
	}

	var mask uint64
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return 0, false, errors.New("empty list item")
		}

		step := 1
		rangePart := part
		if strings.Contains(part, "/") {
			pieces := strings.Split(part, "/")
			if len(pieces) != 2 {
				return 0, false, fmt.Errorf("invalid step syntax %q", part)
			}
			rangePart = pieces[0]
			n, err := strconv.Atoi(pieces[1])
			if err != nil || n <= 0 {
				return 0, false, fmt.Errorf("step must be a positive integer in %q", part)
			}
			step = n
		}

		var start, end int
		switch {
		case rangePart == "*":
			start = minVal
			end = maxVal
			if isDOW {
				// Avoid stepping past 6 onto duplicate Sunday 7 on "*/n".
				end = 6
			}
		case strings.Contains(rangePart, "-"):
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 {
				return 0, false, fmt.Errorf("invalid range %q", rangePart)
			}
			a, err1 := strconv.Atoi(bounds[0])
			b, err2 := strconv.Atoi(bounds[1])
			if err1 != nil || err2 != nil {
				return 0, false, fmt.Errorf("non-numeric range %q", rangePart)
			}
			if a < minVal || a > maxVal || b < minVal || b > maxVal || a > b {
				return 0, false, fmt.Errorf("range %d-%d out of bounds [%d..%d]", a, b, minVal, maxVal)
			}
			start, end = a, b
		default:
			v, err := strconv.Atoi(rangePart)
			if err != nil {
				return 0, false, fmt.Errorf("non-numeric value %q", rangePart)
			}
			if v < minVal || v > maxVal {
				return 0, false, fmt.Errorf("value %d out of bounds [%d..%d]", v, minVal, maxVal)
			}
			start = v
			if strings.Contains(part, "/") {
				end = maxVal
				if isDOW {
					end = 6
				}
			} else {
				end = v
			}
		}

		for v := start; v <= end; v += step {
			bit := v
			if isDOW && bit == 7 {
				bit = 0
			}
			mask |= uint64(1) << uint(bit)
		}
	}
	return mask, false, nil
}

// ValidateScheduleSpec validates a ScheduleSpec declared in artifact.json.
func ValidateScheduleSpec(spec contract.ScheduleSpec) (CronSchedule, string, string, string, error) {
	cronExpr, err := ParseCron(spec.Cron)
	if err != nil {
		return CronSchedule{}, "", "", "", err
	}

	method := strings.ToUpper(strings.TrimSpace(spec.Method))
	if method == "" {
		method = http.MethodPost
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead:
	default:
		return CronSchedule{}, "", "", "", fmt.Errorf("unsupported schedule HTTP method %q", spec.Method)
	}

	cleanPath, rawQuery, err := sanitizeSchedulePath(spec.Path)
	if err != nil {
		return CronSchedule{}, "", "", "", err
	}
	return cronExpr, method, cleanPath, rawQuery, nil
}

func sanitizeSchedulePath(rawPath string) (string, string, error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" || !strings.HasPrefix(rawPath, "/") || strings.HasPrefix(rawPath, "//") {
		return "", "", errors.New("schedule path must start with a single '/'")
	}
	if strings.ContainsRune(rawPath, '\\') || strings.ContainsRune(rawPath, '\x00') {
		return "", "", errors.New("schedule path contains invalid characters")
	}
	u, err := url.Parse(rawPath)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "", "", errors.New("schedule path must be relative")
	}
	for _, seg := range strings.Split(strings.TrimPrefix(u.Path, "/"), "/") {
		if seg == ".." {
			return "", "", errors.New("schedule path must not contain '..'")
		}
	}
	cleaned := path.Clean(u.Path)
	if !strings.HasPrefix(cleaned, "/") {
		return "", "", errors.New("schedule path must stay rooted at '/'")
	}
	return cleaned, u.RawQuery, nil
}
