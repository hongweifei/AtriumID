package main

import (
	"bytes"
	"strings"

	"golang.org/x/net/html"
)

// rewriteBrandText only rewrites human-visible brand terms. It never receives
// URL, form-action or script/style content from the caller.
func rewriteBrandText(value string, brand string) string {
	if value == "" {
		return value
	}
	for _, item := range brandLiteralReplacements {
		value = strings.ReplaceAll(value, item.Find, resolveReplacement(item.Replace, brand))
	}
	for _, item := range compiledWordReplacements {
		value = replaceWordTokens(value, item, brand)
	}
	return value
}

// replaceWordTokens avoids turning a host name such as matrix.example.com into
// a brand host name. Go's regexp engine does not support look-ahead, so the
// trailing dot is checked on the match position instead.
func replaceWordTokens(value string, item compiledWordReplacement, brand string) string {
	matches := item.re.FindAllStringIndex(value, -1)
	if len(matches) == 0 {
		return value
	}
	replacement := resolveReplacement(item.replace, brand)
	var b strings.Builder
	b.Grow(len(value))
	last := 0
	for _, match := range matches {
		start, end := match[0], match[1]
		if item.excludeTrailingDot && end < len(value) && value[end] == '.' {
			continue
		}
		b.WriteString(value[last:start])
		b.WriteString(replacement)
		last = end
	}
	b.WriteString(value[last:])
	return b.String()
}

func resolveReplacement(value, brand string) string {
	if value == "" {
		return brand
	}
	return value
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

	injectBrandAssets(head)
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

func injectBrandAssets(head *html.Node) {
	stylesheet := headAsset(head, "link", brandStylesheetPath)
	script := headAsset(head, "script", brandScriptPath)

	if stylesheet == nil {
		stylesheet = &html.Node{
			Type: html.ElementNode,
			Data: "link",
			Attr: []html.Attribute{
				{Key: "rel", Val: "stylesheet"},
				{Key: "href", Val: brandStylesheetPath},
			},
		}
		if script != nil {
			head.InsertBefore(stylesheet, script)
		} else {
			head.AppendChild(stylesheet)
		}
	}
	if script == nil {
		head.AppendChild(&html.Node{
			Type: html.ElementNode,
			Data: "script",
			Attr: []html.Attribute{
				{Key: "src", Val: brandScriptPath},
				{Key: "defer", Val: ""},
			},
		})
	}
}

func headAsset(head *html.Node, tag, path string) *html.Node {
	for child := head.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && child.Data == tag {
			if attribute(child, "href") == path || attribute(child, "src") == path {
				return child
			}
		}
	}
	return nil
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
		}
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
