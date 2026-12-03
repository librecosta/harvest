package egress

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const robotToken = "HarvestBot"

type robotRule struct {
	Path  string `json:"path"`
	Allow bool   `json:"allow"`
}

type robotsEvidence struct {
	Status string `json:"status"`

	Match string      `json:"match,omitempty"`
	Rules []robotRule `json:"rules,omitempty"`
}

func parseRobots(raw []byte) (robotsEvidence, error) {
	out := robotsEvidence{Status: "verified"}
	if !utf8.Valid(raw) {
		return out, errors.New("invalid robots encoding")
	}
	best := -1
	group := -1
	hasRules := false
	active := false
	var size int
	var malformed, incomplete, content, recognized bool
	for line := range strings.SplitSeq(strings.TrimPrefix(string(raw), "\ufeff"), "\n") {
		line, _, _ = strings.Cut(line, "#")
		content = content || strings.TrimSpace(line) != ""
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		switch key {
		case "user-agent":
			if hasRules {
				group, hasRules, active = -1, false, false
			}
			match := -1
			agent := strings.ToLower(value)
			recognized = recognized || agent == "*" || validProduct(agent)
			if agent == "*" {
				match = 0
			} else if validProduct(agent) && strings.HasPrefix(strings.ToLower(robotToken), agent) {
				match = len(agent)
			}
			if match > group {
				group = match
			}
			if match > best {
				best, size, malformed, incomplete = match, 0, false, false
				out.Rules = nil
				out.Match = agent
			}
			active = group >= 0 && group == best
		case "allow", "disallow":
			hasRules = true
			if !active || value == "" {
				continue
			}
			path, valid := robotOctets(value, true)
			if !valid {
				malformed = true
				continue
			}
			if len(path) > 1024 || len(out.Rules) == 256 || size+len(path) > 12<<10 {
				incomplete = true
				continue
			}
			out.Rules = append(out.Rules, robotRule{path, key == "allow"})
			size += len(path)
		case "sitemap":
			recognized = true
		}
	}
	if malformed {
		return out, errors.New("malformed robots rule")
	}
	if incomplete {
		return out, ErrBudget
	}
	if content && !recognized {
		return out, errors.New("unrecognized robots policy")
	}
	orderRobots(&out)
	return out, nil
}

func orderRobots(v *robotsEvidence) {
	slices.SortFunc(v.Rules, func(a, b robotRule) int {
		if a.Path != b.Path {
			return strings.Compare(a.Path, b.Path)
		}
		if a.Allow == b.Allow {
			return 0
		}
		if a.Allow {
			return -1
		}
		return 1
	})
	v.Rules = slices.Compact(v.Rules)
}

func validProduct(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func robotOctets(value string, pattern bool) (string, bool) {
	if !strings.HasPrefix(value, "/") {
		return "", false
	}
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c == '%' {
			if i+2 >= len(value) {
				return "", false
			}
			pair := strings.ToUpper(value[i+1 : i+3])
			a, b := strings.IndexByte(hex, pair[0]), strings.IndexByte(hex, pair[1])
			if a < 0 || b < 0 {
				return "", false
			}
			c = byte(a<<4 | b)
			i += 2
			if !unreserved(c) {
				out.WriteByte('%')
				out.WriteString(pair)
				continue
			}
		} else if !unreserved(c) && !strings.ContainsRune(":/?[]@!&'()+,;=", rune(c)) &&
			!(pattern && (c == '*' || c == '$' && i == len(value)-1)) {
			out.WriteByte('%')
			out.WriteByte(hex[c>>4])
			out.WriteByte(hex[c&15])
			continue
		}
		out.WriteByte(c)
	}
	return out.String(), true
}

func unreserved(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~", rune(c))
}

func (v robotsEvidence) allows(uri string) (bool, error) {
	if v.Status == "missing" {
		return true, nil
	}
	path, ok := robotOctets(uri, false)
	if !ok || v.Status != "verified" {
		return false, errors.New("unknown robots policy")
	}
	allowed, best := true, -1
	for _, r := range v.Rules {
		pattern, anchor := strings.CutSuffix(r.Path, "$")
		n := len(strings.ReplaceAll(pattern, "*", ""))
		if n < best {
			continue
		}
		if !strings.Contains(pattern, "*") {
			if !strings.HasPrefix(path, pattern) || (anchor && path != pattern) {
				continue
			}
		} else {
			pieces := strings.Split(pattern, "*")
			for i := range pieces {
				pieces[i] = regexp.QuoteMeta(pieces[i])
			}
			expr := "^" + strings.Join(pieces, ".*")
			if anchor {
				expr += "$"
			}
			matched, err := regexp.MatchString(expr, path)
			if err != nil || !matched {
				continue
			}
		}
		if n > best {
			allowed, best = r.Allow, n
		} else {
			allowed = allowed || r.Allow
		}
	}
	return allowed, nil
}

type cachedRobots struct {
	value   robotsEvidence
	expires time.Time
}

type robotsCheckKey struct{}

// A policy fetch uses the assigned path and the same request budget as the page.
func (s *Session) checkRobots(req *http.Request) error {
	if len(s.plan.Paths) != 1 {
		return ErrPolicy
	}
	host := req.URL.Scheme + "://" + req.URL.Host
	key := s.plan.Profile + "\x00" + s.plan.Paths[0].ID + "\x00" + host
	s.pool.mu.Lock()
	cached, ok := s.pool.robots[key]
	s.pool.mu.Unlock()
	if !ok || time.Now().After(cached.expires) {
		value, err := s.loadRobots(req, host)
		if err != nil {
			return err
		}
		cached = cachedRobots{value, time.Now().Add(time.Hour)}
		s.pool.mu.Lock()
		for len(s.pool.robots) >= 256 {
			for k := range s.pool.robots {
				delete(s.pool.robots, k)
				break
			}
		}
		if s.pool.robots == nil {
			s.pool.robots = make(map[string]cachedRobots)
		}
		s.pool.robots[key] = cached
		s.pool.mu.Unlock()
	}
	allowed, err := cached.value.allows(req.URL.RequestURI())
	if err != nil {
		return ErrRobotsUnknown
	}
	if !allowed {
		return ErrRobotsBlocked
	}
	return nil
}

func (s *Session) loadRobots(page *http.Request, host string) (robotsEvidence, error) {
	ctx := context.WithValue(page.Context(), robotsCheckKey{}, host)
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, host+RobotsPath, nil)
	if err != nil {
		return robotsEvidence{}, ErrPolicy
	}
	r.Header.Set("Accept", "text/plain")
	r.Header.Set("User-Agent", UserAgent)
	res, err := s.RoundTrip(r)
	if err != nil {
		return robotsEvidence{}, err
	}
	if redirectStatus(res.StatusCode) {
		location, locationErr := res.Location()
		if locationErr == nil && WebCanonicalHop(r.URL, location) && location.RequestURI() == RobotsPath && location.Fragment == "" {
			res.Body.Close()
			next := location.Scheme + "://" + location.Host
			r = r.Clone(context.WithValue(page.Context(), robotsCheckKey{}, next))
			r.URL, r.Host = location, ""
			res, err = s.RoundTrip(r)
			if err != nil {
				return robotsEvidence{}, err
			}
		}
	}
	defer res.Body.Close()
	if TemporaryStatus(res.StatusCode) {
		return robotsEvidence{}, ErrUpstreamUnavailable
	}
	switch res.StatusCode {
	case http.StatusNotFound, http.StatusGone:
		return robotsEvidence{Status: "missing"}, nil
	case http.StatusUnauthorized:
		return robotsEvidence{}, ErrUpstreamUnauthorized
	case http.StatusForbidden:
		return robotsEvidence{}, ErrUpstreamForbidden
	case http.StatusTooManyRequests:
		return robotsEvidence{}, ErrUpstreamThrottled
	case http.StatusOK:
		raw, err := ReadBounded(res, 512<<10, false)
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrBodyInterrupted) {
			return robotsEvidence{}, err
		}
		if err == nil {
			value, err := parseRobots(raw)
			if err == nil {
				return value, nil
			}
		}
	}
	return robotsEvidence{}, ErrRobotsUnknown
}
