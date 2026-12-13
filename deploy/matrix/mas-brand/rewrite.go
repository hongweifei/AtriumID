package main

import (
	"bytes"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

var (
	reMatrixAuthenticationService = regexp.MustCompile(`Matrix Authentication Service`)
	reMatrixID                    = regexp.MustCompile(`\bMatrix ID\b`)
	reMatrix                      = regexp.MustCompile(`\bMatrix\b`)
	reHomeserver                  = regexp.MustCompile(`\bHomeserver\b`)
	reHomeserverLower             = regexp.MustCompile(`\bhomeserver\b`)
	reHomeServer                  = regexp.MustCompile(`\bHome [Ss]erver\b`)
)

const replacementOrganizationAccount = "组织账号"
const replacementServerAddress = "服务地址"

// rewriteBrandText only rewrites human-visible brand terms. It never receives
// URL, form-action or script/style content from the caller.
func rewriteBrandText(value string, brand string) string {
	if value == "" {
		return value
	}
	value = reMatrixAuthenticationService.ReplaceAllLiteralString(value, brand)
	value = reMatrixID.ReplaceAllLiteralString(value, replacementOrganizationAccount)
	value = replaceMatrixTokens(value, brand)
	value = reHomeserver.ReplaceAllLiteralString(value, replacementServerAddress)
	value = reHomeserverLower.ReplaceAllLiteralString(value, replacementServerAddress)
	value = reHomeServer.ReplaceAllLiteralString(value, replacementServerAddress)
	return value
}

// replaceMatrixTokens avoids turning a host name such as matrix.example.com
// into a brand host name. Go's regexp engine does not support look-ahead.
func replaceMatrixTokens(value, brand string) string {
	matches := reMatrix.FindAllStringIndex(value, -1)
	if len(matches) == 0 {
		return value
	}
	var b strings.Builder
	b.Grow(len(value))
	last := 0
	for _, match := range matches {
		start, end := match[0], match[1]
		if end < len(value) && value[end] == '.' {
			continue
		}
		b.WriteString(value[last:start])
		b.WriteString(brand)
		last = end
	}
	b.WriteString(value[last:])
	return b.String()
}

func transformHTML(input []byte, cfg brandConfig) ([]byte, bool) {
	if !looksLikeFullDocument(input) {
		return input, false
	}
	doc, err := html.Parse(bytes.NewReader(input))
	if err != nil {
		return input, false
	}
	head := findElement(doc, "head")
	body := findElement(doc, "body")
	if head == nil || body == nil || findElement(doc, "html") == nil {
		return input, false
	}

	injectStylesheet(head)
	rewriteTree(doc, cfg.BrandName)

	var output bytes.Buffer
	if err := html.Render(&output, doc); err != nil {
		return input, false
	}
	return output.Bytes(), true
}

func looksLikeFullDocument(input []byte) bool {
	lower := bytes.ToLower(input)
	return bytes.Contains(lower, []byte("<html")) &&
		bytes.Contains(lower, []byte("<head")) &&
		bytes.Contains(lower, []byte("<body")) &&
		bytes.Contains(lower, []byte("</html>"))
}

func injectStylesheet(head *html.Node) {
	for child := head.FirstChild; child != nil; child = child.NextSibling {
		if child.Type != html.ElementNode || child.Data != "link" {
			continue
		}
		if attribute(child, "href") == brandStylesheetPath {
			return
		}
	}
	head.AppendChild(&html.Node{
		Type: html.ElementNode,
		Data: "link",
		Attr: []html.Attribute{
			{Key: "rel", Val: "stylesheet"},
			{Key: "href", Val: brandStylesheetPath},
		},
	})
}

func rewriteTree(root *html.Node, brand string) {
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			if shouldRewriteTextNode(n) {
				n.Data = rewriteBrandText(n.Data, brand)
			}
		case html.ElementNode:
			rewriteElementAttributes(n, brand)
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(root)
}

func shouldRewriteTextNode(n *html.Node) bool {
	if strings.TrimSpace(n.Data) == "" {
		return false
	}
	if hasAncestor(n, "script") || hasAncestor(n, "style") ||
		hasAncestor(n, "code") || hasAncestor(n, "pre") ||
		hasAncestor(n, "kbd") || hasAncestor(n, "samp") ||
		hasAncestor(n, "textarea") {
		return false
	}
	if hasAncestor(n, "head") && !hasAncestor(n, "title") {
		return false
	}
	return !looksOpaque(strings.TrimSpace(n.Data))
}

// looksOpaque keeps protocol identifiers, URLs and Matrix IDs intact even when
// they happen to contain a brand word.
func looksOpaque(value string) bool {
	if strings.Contains(value, "://") || strings.Contains(value, "/_matrix/") {
		return true
	}
	if strings.HasPrefix(value, "@") && strings.Contains(value, ":") {
		return true
	}
	return false
}

func rewriteElementAttributes(n *html.Node, brand string) {
	for i := range n.Attr {
		attr := &n.Attr[i]
		switch strings.ToLower(attr.Key) {
		case "placeholder", "title", "aria-label", "alt":
			attr.Val = rewriteBrandText(attr.Val, brand)
		case "value":
			if n.Data == "input" && inputValueIsVisible(n) {
				attr.Val = rewriteBrandText(attr.Val, brand)
			}
		case "content":
			if n.Data == "meta" && strings.EqualFold(attribute(n, "name"), "description") {
				attr.Val = rewriteBrandText(attr.Val, brand)
			}
		}
	}
}

func inputValueIsVisible(n *html.Node) bool {
	switch strings.ToLower(attribute(n, "type")) {
	case "", "text", "search", "email", "tel", "url":
		return true
	default:
		return false
	}
}

func findElement(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if found := findElement(child, tag); found != nil {
			return found
		}
	}
	return nil
}

func hasAncestor(n *html.Node, tag string) bool {
	for parent := n.Parent; parent != nil; parent = parent.Parent {
		if parent.Type == html.ElementNode && parent.Data == tag {
			return true
		}
	}
	return false
}

func attribute(n *html.Node, key string) string {
	for _, attr := range n.Attr {
		if strings.EqualFold(attr.Key, key) {
			return attr.Val
		}
	}
	return ""
}
