// Package storelinks reads developer destinations in the Steam app sidebar.
package storelinks

import (
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func class(n *html.Node, token string) bool {
	return slices.Contains(strings.Fields(attr(n, "class")), token)
}

func steamHost(host string) bool {
	for _, domain := range []string{"steampowered.com", "steamcommunity.com", "steamstatic.com", "steamgames.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

// Destination decodes Steam's redirect exactly once. No destination is fetched.
func Destination(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if (u.Scheme == "https" || u.Scheme == "http") && (host == "steamcommunity.com" || host == "store.steampowered.com") && strings.TrimSuffix(u.Path, "/") == "/linkfilter" {
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil || len(q["u"])+len(q["url"]) != 1 {
			return ""
		}
		raw = strings.TrimSpace(q.Get("u") + q.Get("url"))
		u, err = url.Parse(raw)
	}
	if err != nil || len(raw) > 2048 || u.User != nil || u.Scheme != "https" && u.Scheme != "http" ||
		!strings.Contains(u.Hostname(), ".") || strings.ContainsAny(raw, "\\\r\n\t ") || steamHost(strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))) {
		return ""
	}
	return u.String()
}

type Link struct {
	Platform string `json:"platform"`
	URL      string `json:"url"`
}

func label(a *html.Node) string {
	var text strings.Builder
	for n := range a.Descendants() {
		if n.Type == html.TextNode {
			text.WriteString(n.Data)
		}
	}
	return strings.TrimSpace(text.String())
}

// Parse requires a matching canonical page, the details panel and its Steam
// navigation footer. An age gate or a missing panel is not an empty list.
func Parse(r io.Reader, app string) ([]Link, error) {
	doc, err := html.Parse(r)
	if err != nil {
		return nil, err
	}
	var panel *html.Node
	matched := false
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		if n.Data == "link" && attr(n, "rel") == "canonical" {
			matched = strings.HasPrefix(attr(n, "href"), "https://store.steampowered.com/app/"+app+"/")
		}
		if attr(n, "id") == "appDetailsUnderlinedLinks" {
			panel = n
		}
	}
	if !matched || panel == nil {
		return nil, errors.New("missing Steam app details")
	}
	links := []Link{}
	seen := map[string]bool{}
	var metadata *html.Node
	for n := range panel.Descendants() {
		if attr(n, "id") == "genresAndManufacturer" {
			metadata = n
			continue
		}
		if metadata == nil || n.Data != "a" || n.Parent.Parent != metadata.Parent || n.Parent == metadata || !class(n.Parent, "details_block") {
			continue
		}
		if !class(n, "linkbar") {
			return nil, errors.New("unrecognized Steam details anchor")
		}
		if class(n, "responsive_chevron_right") {
			return links, nil
		}
		var platform string
		for child := range n.Descendants() {
			if class(child, "social_account") {
				platform = label(child)
				break
			}
		}
		if platform == "" {
			switch label(n) {
			case "Visit the website":
				platform = "Website"
			case "View privacy policy", "View the manual", "View the quick reference":
				continue
			default:
				return nil, errors.New("unrecognized Steam link label")
			}
		}
		target := Destination(attr(n, "href"))
		if target == "" {
			return nil, errors.New("unrecognized Steam destination")
		}
		if !seen[target] {
			seen[target] = true
			links = append(links, Link{platform, target})
		}
	}
	return nil, errors.New("missing Steam navigation boundary")
}
