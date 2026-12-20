package websearch

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	xhtml "golang.org/x/net/html"
)

// PageMetadata holds structured metadata extracted from an HTML document's
// <title>, <meta>, <link rel="canonical">, <time>, and JSON-LD blocks.
type PageMetadata struct {
	Title        string `json:"title,omitempty"`
	PublishedAt  string `json:"published_at,omitempty"`
	Author       string `json:"author,omitempty"`
	CanonicalURL string `json:"canonical_url,omitempty"`
	Description  string `json:"description,omitempty"`
}

// ExtractReadableMarkdown parses rawHTML with golang.org/x/net/html, extracts structured
// PageMetadata, strips navigation/boilerplate/script/style noise, prefers substantial
// <main> or <article> subtrees (>200 runes), and converts the DOM into clean Markdown
// preserving headings, lists, blockquotes, tables, code blocks, and absolute links.
func ExtractReadableMarkdown(rawHTML, baseURL string) (string, PageMetadata, error) {
	doc, err := xhtml.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return "", PageMetadata{}, err
	}

	var base *url.URL
	if strings.TrimSpace(baseURL) != "" {
		if u, uErr := url.Parse(strings.TrimSpace(baseURL)); uErr == nil {
			base = u
		}
	}

	meta := extractPageMetadata(doc, base)
	root := selectContentRoot(doc)

	r := &mdRenderer{base: base}
	r.renderNode(root)
	md := finalizeMarkdown(r.buf.String())

	return md, meta, nil
}

// FormatMetadataHeader renders non-empty metadata fields into a concise plain header
// suitable for prepending to cleaned page Markdown.
func FormatMetadataHeader(meta PageMetadata) string {
	var lines []string
	if meta.Title != "" {
		lines = append(lines, "Title: "+meta.Title)
	}
	if meta.PublishedAt != "" {
		lines = append(lines, "Published: "+meta.PublishedAt)
	}
	if meta.Author != "" {
		lines = append(lines, "Author: "+meta.Author)
	}
	if meta.CanonicalURL != "" {
		lines = append(lines, "Canonical URL: "+meta.CanonicalURL)
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n\n"
}

// --- Metadata Extraction ---

type ldExtracted struct {
	headline      string
	datePublished string
	author        string
	url           string
}

func extractPageMetadata(doc *xhtml.Node, base *url.URL) PageMetadata {
	var (
		titleTag     string
		ogTitle      string
		twitterTitle string
		metaPub      string
		ogPub        string
		timePub      string
		metaAuthor   string
		ogAuthor     string
		linkCanon    string
		ogURL        string
		metaDesc     string
		ogDesc       string
		ld           ldExtracted
	)

	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode {
			tag := strings.ToLower(n.Data)
			switch tag {
			case "title":
				if titleTag == "" {
					titleTag = collapseSpaces(collectRawText(n))
				}
			case "meta":
				prop := strings.ToLower(strings.TrimSpace(getAttr(n, "property")))
				name := strings.ToLower(strings.TrimSpace(getAttr(n, "name")))
				content := collapseSpaces(getAttr(n, "content"))
				if content != "" {
					switch prop {
					case "og:title":
						if ogTitle == "" {
							ogTitle = content
						}
					case "article:published_time", "og:published_time":
						if ogPub == "" {
							ogPub = content
						}
					case "article:author", "author":
						if ogAuthor == "" {
							ogAuthor = content
						}
					case "og:url":
						if ogURL == "" {
							ogURL = content
						}
					case "og:description":
						if ogDesc == "" {
							ogDesc = content
						}
					}
					switch name {
					case "author", "dc.creator", "byl":
						if metaAuthor == "" {
							metaAuthor = content
						}
					case "date", "pubdate", "publishdate", "publish-date", "article:published_time", "dc.date", "dc.date.issued", "dcterms.created", "parsely-pub-date":
						if metaPub == "" {
							metaPub = content
						}
					case "description":
						if metaDesc == "" {
							metaDesc = content
						}
					case "twitter:title":
						if twitterTitle == "" {
							twitterTitle = content
						}
					}
				}
			case "link":
				rel := strings.ToLower(strings.TrimSpace(getAttr(n, "rel")))
				for _, tok := range strings.Fields(rel) {
					if tok == "canonical" && linkCanon == "" {
						href := strings.TrimSpace(getAttr(n, "href"))
						if href != "" {
							linkCanon = href
						}
					}
				}
			case "time":
				if timePub == "" {
					if dt := strings.TrimSpace(getAttr(n, "datetime")); dt != "" {
						timePub = dt
					}
				}
			case "script":
				t := strings.ToLower(strings.TrimSpace(getAttr(n, "type")))
				if strings.Contains(t, "ld+json") {
					raw := strings.TrimSpace(collectRawText(n))
					if raw != "" {
						var parsed any
						if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
							extractJSONLD(parsed, &ld)
						}
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	meta := PageMetadata{
		Title:        firstNonEmpty(ld.headline, ogTitle, titleTag, twitterTitle),
		PublishedAt:  firstNonEmpty(ld.datePublished, ogPub, metaPub, timePub),
		Author:       firstNonEmpty(ld.author, metaAuthor, ogAuthor),
		CanonicalURL: firstNonEmpty(linkCanon, ogURL, ld.url),
		Description:  firstNonEmpty(metaDesc, ogDesc),
	}
	if meta.CanonicalURL != "" {
		if resolved := resolveAbsoluteURL(base, meta.CanonicalURL); resolved != "" {
			meta.CanonicalURL = resolved
		}
	}
	return meta
}

func extractJSONLD(v any, out *ldExtracted) {
	switch val := v.(type) {
	case []any:
		for _, item := range val {
			extractJSONLD(item, out)
		}
	case map[string]any:
		if graph, ok := val["@graph"]; ok {
			extractJSONLD(graph, out)
		}
		if out.headline == "" {
			if s, ok := val["headline"].(string); ok && strings.TrimSpace(s) != "" {
				out.headline = collapseSpaces(s)
			} else if isArticleLDType(val["@type"]) {
				if s, ok := val["name"].(string); ok && strings.TrimSpace(s) != "" {
					out.headline = collapseSpaces(s)
				}
			}
		}
		if out.datePublished == "" {
			for _, k := range []string{"datePublished", "dateCreated", "uploadDate"} {
				if s, ok := val[k].(string); ok && strings.TrimSpace(s) != "" {
					out.datePublished = strings.TrimSpace(s)
					break
				}
			}
		}
		if out.author == "" {
			if rawAuth, ok := val["author"]; ok {
				if a := extractLDAuthor(rawAuth); a != "" {
					out.author = a
				}
			}
		}
		if out.url == "" {
			if s, ok := val["url"].(string); ok && strings.TrimSpace(s) != "" {
				out.url = strings.TrimSpace(s)
			} else if meop, ok := val["mainEntityOfPage"]; ok {
				switch m := meop.(type) {
				case string:
					if strings.TrimSpace(m) != "" {
						out.url = strings.TrimSpace(m)
					}
				case map[string]any:
					if id, ok := m["@id"].(string); ok && strings.TrimSpace(id) != "" {
						out.url = strings.TrimSpace(id)
					} else if u, ok := m["url"].(string); ok && strings.TrimSpace(u) != "" {
						out.url = strings.TrimSpace(u)
					}
				}
			}
		}
	}
}

func isArticleLDType(t any) bool {
	check := func(s string) bool {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "article", "newsarticle", "blogposting", "techarticle", "report", "scholarlyarticle":
			return true
		}
		return false
	}
	switch v := t.(type) {
	case string:
		return check(v)
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && check(s) {
				return true
			}
		}
	}
	return false
}

func extractLDAuthor(v any) string {
	switch a := v.(type) {
	case string:
		return collapseSpaces(a)
	case map[string]any:
		if name, ok := a["name"].(string); ok {
			return collapseSpaces(name)
		}
	case []any:
		var names []string
		for _, item := range a {
			if s := extractLDAuthor(item); s != "" {
				names = append(names, s)
			}
		}
		return strings.Join(names, ", ")
	}
	return ""
}

// --- Boilerplate Stripping & Root Selection ---

var stripTags = map[string]bool{
	"script":   true,
	"style":    true,
	"noscript": true,
	"svg":      true,
	"nav":      true,
	"header":   true,
	"footer":   true,
	"aside":    true,
	"iframe":   true,
	"form":     true,
	"template": true,
	"dialog":   true,
	"canvas":   true,
	"object":   true,
	"embed":    true,
	"button":   true,
	"input":    true,
	"select":   true,
	"textarea": true,
	"menu":     true,
}

var stripRoles = map[string]bool{
	"navigation":    true,
	"banner":        true,
	"contentinfo":   true,
	"complementary": true,
	"search":        true,
	"dialog":        true,
	"alertdialog":   true,
	"menubar":       true,
	"toolbar":       true,
}

var positiveContentHints = []string{
	"article-body", "article-content", "post-content", "post-body",
	"entry-content", "main-content", "markdown-body", "prose",
}

var boilerplateTokens = map[string]bool{
	"cookie":             true,
	"cookies":            true,
	"cookie-banner":      true,
	"cookie-consent":     true,
	"cookie-notice":      true,
	"cookie-bar":         true,
	"cookiebanner":       true,
	"cookieconsent":      true,
	"consent":            true,
	"consent-banner":     true,
	"consent-modal":      true,
	"onetrust":           true,
	"gdpr":               true,
	"ccpa":               true,
	"ad":                 true,
	"ads":                true,
	"ad-slot":            true,
	"ad-banner":          true,
	"ad-container":       true,
	"ad-wrapper":         true,
	"ad-unit":            true,
	"adsense":            true,
	"advert":             true,
	"advertisement":      true,
	"sponsored":          true,
	"sponsored-content":  true,
	"promo-banner":       true,
	"google-ad":          true,
	"dfp-ad":             true,
	"outbrain":           true,
	"taboola":            true,
	"navbar":             true,
	"nav-bar":            true,
	"nav":                true,
	"topbar":             true,
	"top-bar":            true,
	"sidebar":            true,
	"side-bar":           true,
	"breadcrumb":         true,
	"breadcrumbs":        true,
	"site-header":        true,
	"site-footer":        true,
	"page-header":        true,
	"page-footer":        true,
	"newsletter":         true,
	"subscribe-box":      true,
	"subscribe-banner":   true,
	"social-share":       true,
	"share-buttons":      true,
	"share-bar":          true,
	"related-posts":      true,
	"recommended-posts":  true,
	"skip-link":          true,
	"sr-only":            true,
	"visually-hidden":    true,
	"screen-reader-text": true,
	"modal":              true,
	"popup":              true,
	"overlay-banner":     true,
	"paywall":            true,
	"footer":             true,
	"header":             true,
}

var reHiddenStyle = regexp.MustCompile(`(?i)(?:display\s*:\s*none|visibility\s*:\s*hidden)`)

func shouldStripNode(n *xhtml.Node) bool {
	if n == nil || n.Type != xhtml.ElementNode {
		return false
	}
	tag := strings.ToLower(n.Data)
	if stripTags[tag] {
		return true
	}

	var classAttr, idAttr, styleAttr, roleAttr, ariaHidden string
	hasHidden := false
	for _, a := range n.Attr {
		switch strings.ToLower(a.Key) {
		case "hidden":
			if !strings.EqualFold(strings.TrimSpace(a.Val), "until-found") {
				hasHidden = true
			}
		case "aria-hidden":
			ariaHidden = strings.ToLower(strings.TrimSpace(a.Val))
		case "style":
			styleAttr = a.Val
		case "role":
			roleAttr = strings.ToLower(strings.TrimSpace(a.Val))
		case "class":
			classAttr = strings.ToLower(a.Val)
		case "id":
			idAttr = strings.ToLower(a.Val)
		}
	}

	if hasHidden || ariaHidden == "true" {
		return true
	}
	if styleAttr != "" && reHiddenStyle.MatchString(styleAttr) {
		return true
	}

	// Never strip top-level semantic containers by role/class heuristics.
	if tag == "html" || tag == "body" || tag == "main" || tag == "article" {
		return false
	}

	if roleAttr != "" && stripRoles[roleAttr] {
		return true
	}

	combined := classAttr + " " + idAttr
	if strings.TrimSpace(combined) == "" {
		return false
	}
	for _, pos := range positiveContentHints {
		if strings.Contains(combined, pos) {
			return false
		}
	}
	for _, tok := range strings.Fields(combined) {
		if boilerplateTokens[tok] {
			return true
		}
		// Match prefix/suffix patterns like "cookie-popup-v2" or "ad-leaderboard" or "onetrust-banner-sdk".
		if strings.HasPrefix(tok, "cookie-") || strings.HasPrefix(tok, "cookie_") ||
			strings.HasPrefix(tok, "onetrust-") || strings.HasPrefix(tok, "gdpr-") ||
			strings.HasPrefix(tok, "ad-") || strings.HasPrefix(tok, "ads-") ||
			strings.HasSuffix(tok, "-ad") || strings.HasSuffix(tok, "-ads") ||
			strings.Contains(tok, "cookie-banner") || strings.Contains(tok, "cookie-consent") ||
			strings.Contains(tok, "advert") {
			return true
		}
	}
	return false
}

const minSubstantialRunes = 200

func selectContentRoot(doc *xhtml.Node) *xhtml.Node {
	var mains []*xhtml.Node
	var articles []*xhtml.Node
	var body *xhtml.Node

	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode {
			if shouldStripNode(n) {
				return
			}
			switch strings.ToLower(n.Data) {
			case "body":
				if body == nil {
					body = n
				}
			case "main":
				mains = append(mains, n)
			case "article":
				articles = append(articles, n)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	bestNode := func(nodes []*xhtml.Node) (*xhtml.Node, int) {
		var best *xhtml.Node
		bestLen := 0
		for _, cand := range nodes {
			l := visibleRuneCount(cand)
			if l > bestLen {
				best = cand
				bestLen = l
			}
		}
		return best, bestLen
	}

	if m, nRunes := bestNode(mains); m != nil && nRunes > minSubstantialRunes {
		return m
	}
	if a, nRunes := bestNode(articles); a != nil && nRunes > minSubstantialRunes {
		return a
	}
	if body != nil {
		return body
	}
	return doc
}

func visibleRuneCount(root *xhtml.Node) int {
	var b strings.Builder
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && shouldStripNode(n) {
			return
		}
		if n.Type == xhtml.TextNode {
			b.WriteString(n.Data)
			b.WriteByte(' ')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return len([]rune(collapseSpaces(b.String())))
}

// --- DOM to Markdown Renderer ---

type mdRenderer struct {
	buf       strings.Builder
	base      *url.URL
	listDepth int
	inLink    bool
}

func (r *mdRenderer) ensureBlankLine() {
	s := r.buf.String()
	if len(s) == 0 {
		return
	}
	if strings.HasSuffix(s, "\n\n") {
		return
	}
	if strings.HasSuffix(s, "\n") {
		r.buf.WriteByte('\n')
		return
	}
	r.buf.WriteString("\n\n")
}

func (r *mdRenderer) ensureNewline() {
	s := r.buf.String()
	if len(s) == 0 || strings.HasSuffix(s, "\n") {
		return
	}
	r.buf.WriteByte('\n')
}

func (r *mdRenderer) renderNode(n *xhtml.Node) {
	if n == nil {
		return
	}
	switch n.Type {
	case xhtml.DocumentNode:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			r.renderNode(c)
		}
	case xhtml.TextNode:
		txt := collapseInlineSpacePreserveEdges(n.Data)
		if txt == "" {
			return
		}
		// Avoid leading space right after a newline or start of buffer.
		cur := r.buf.String()
		if txt == " " && (len(cur) == 0 || strings.HasSuffix(cur, "\n") || strings.HasSuffix(cur, " ")) {
			return
		}
		if strings.HasPrefix(txt, " ") && (len(cur) == 0 || strings.HasSuffix(cur, "\n") || strings.HasSuffix(cur, " ")) {
			txt = strings.TrimLeft(txt, " ")
		}
		r.buf.WriteString(txt)
	case xhtml.ElementNode:
		if shouldStripNode(n) {
			return
		}
		tag := strings.ToLower(n.Data)
		switch tag {
		case "head":
			return
		case "h1", "h2", "h3", "h4", "h5", "h6":
			level := int(tag[1] - '0')
			text := r.renderInline(n)
			if text != "" {
				r.ensureBlankLine()
				r.buf.WriteString(strings.Repeat("#", level))
				r.buf.WriteByte(' ')
				r.buf.WriteString(text)
				r.buf.WriteByte('\n')
			}
		case "p":
			text := r.renderInline(n)
			if text != "" {
				r.ensureBlankLine()
				r.buf.WriteString(text)
				r.buf.WriteByte('\n')
			}
		case "br":
			r.buf.WriteByte('\n')
		case "hr":
			r.ensureBlankLine()
			r.buf.WriteString("---\n")
		case "pre":
			r.renderPre(n)
		case "code":
			r.renderInlineCode(n)
		case "blockquote":
			r.renderBlockquote(n)
		case "ul":
			r.renderList(n, false)
		case "ol":
			r.renderList(n, true)
		case "table":
			r.renderTable(n)
		case "a":
			r.renderLink(n)
		case "img":
			r.renderImage(n)
		case "strong", "b":
			text := r.renderInline(n)
			if text != "" {
				r.writeInlineWithEdgeSpace(n, "**"+text+"**")
			}
		case "em", "i":
			text := r.renderInline(n)
			if text != "" {
				r.writeInlineWithEdgeSpace(n, "*"+text+"*")
			}
		case "del", "s":
			text := r.renderInline(n)
			if text != "" {
				r.writeInlineWithEdgeSpace(n, "~~"+text+"~~")
			}
		case "div", "section", "article", "main", "figure", "figcaption", "details", "summary", "dl", "dt", "dd", "address":
			before := r.buf.Len()
			if before > 0 {
				r.ensureBlankLine()
			}
			mark := r.buf.Len()
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				r.renderNode(c)
			}
			if r.buf.Len() > mark {
				r.ensureNewline()
			}
		default:
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				r.renderNode(c)
			}
		}
	}
}

func (r *mdRenderer) writeInlineWithEdgeSpace(_ *xhtml.Node, rendered string) {
	r.buf.WriteString(rendered)
}

func (r *mdRenderer) renderInline(n *xhtml.Node) string {
	sub := &mdRenderer{base: r.base, listDepth: r.listDepth, inLink: r.inLink}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		sub.renderNode(c)
	}
	return collapseInlineMultiline(sub.buf.String())
}

func (r *mdRenderer) renderPre(n *xhtml.Node) {
	lang := ""
	codeNode := n
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode && strings.EqualFold(c.Data, "code") {
			codeNode = c
			lang = detectCodeLang(getAttr(c, "class"))
			break
		}
	}
	if lang == "" {
		lang = detectCodeLang(getAttr(n, "class"))
	}
	raw := collectRawText(codeNode)
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.TrimPrefix(raw, "\n")
	raw = strings.TrimRight(raw, "\n \t")
	if strings.TrimSpace(raw) == "" {
		return
	}
	fence := "```"
	if strings.Contains(raw, "```") {
		fence = "````"
	}
	r.ensureBlankLine()
	r.buf.WriteString(fence)
	r.buf.WriteString(lang)
	r.buf.WriteByte('\n')
	r.buf.WriteString(raw)
	r.buf.WriteByte('\n')
	r.buf.WriteString(fence)
	r.buf.WriteByte('\n')
}

func (r *mdRenderer) renderInlineCode(n *xhtml.Node) {
	raw := collapseSpaces(collectRawText(n))
	if raw == "" {
		return
	}
	if strings.Contains(raw, "`") {
		r.buf.WriteString("`` " + raw + " ``")
		return
	}
	r.buf.WriteString("`" + raw + "`")
}

func (r *mdRenderer) renderBlockquote(n *xhtml.Node) {
	sub := &mdRenderer{base: r.base}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		sub.renderNode(c)
	}
	inner := finalizeMarkdown(sub.buf.String())
	if inner == "" {
		return
	}
	r.ensureBlankLine()
	for _, line := range strings.Split(inner, "\n") {
		if strings.TrimSpace(line) == "" {
			r.buf.WriteString(">\n")
		} else {
			r.buf.WriteString("> " + line + "\n")
		}
	}
}

func (r *mdRenderer) renderList(n *xhtml.Node, ordered bool) {
	if r.listDepth == 0 {
		r.ensureBlankLine()
	} else {
		r.ensureNewline()
	}

	idx := 1
	if ordered {
		if startAttr := strings.TrimSpace(getAttr(n, "start")); startAttr != "" {
			if v, err := strconv.Atoi(startAttr); err == nil && v > 0 {
				idx = v
			}
		}
	}

	indent := strings.Repeat("  ", r.listDepth)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != xhtml.ElementNode || shouldStripNode(c) {
			continue
		}
		if !strings.EqualFold(c.Data, "li") {
			continue
		}
		r.renderListItem(c, indent, ordered, idx)
		if ordered {
			idx++
		}
	}
}

func (r *mdRenderer) renderListItem(li *xhtml.Node, indent string, ordered bool, idx int) {
	var textParts []string
	var nestedLists []*xhtml.Node

	sub := &mdRenderer{base: r.base, listDepth: r.listDepth + 1}
	flushSub := func() {
		if s := collapseInlineMultiline(sub.buf.String()); s != "" {
			textParts = append(textParts, s)
		}
		sub.buf.Reset()
	}

	for c := li.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode && (strings.EqualFold(c.Data, "ul") || strings.EqualFold(c.Data, "ol")) {
			flushSub()
			nestedLists = append(nestedLists, c)
			continue
		}
		sub.renderNode(c)
	}
	flushSub()

	content := strings.TrimSpace(strings.Join(textParts, " "))
	if content != "" {
		r.ensureNewline()
		r.buf.WriteString(indent)
		if ordered {
			r.buf.WriteString(fmt.Sprintf("%d. ", idx))
		} else {
			r.buf.WriteString("- ")
		}
		r.buf.WriteString(content)
		r.buf.WriteByte('\n')
	}

	r.listDepth++
	for _, nl := range nestedLists {
		r.renderList(nl, strings.EqualFold(nl.Data, "ol"))
	}
	r.listDepth--
}

func (r *mdRenderer) renderTable(table *xhtml.Node) {
	var rows [][]string
	var collectRows func(*xhtml.Node)
	collectRows = func(n *xhtml.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != xhtml.ElementNode || shouldStripNode(c) {
				continue
			}
			tag := strings.ToLower(c.Data)
			switch tag {
			case "table":
				// Do not flatten nested tables into outer rows.
				continue
			case "tr":
				var row []string
				for cell := c.FirstChild; cell != nil; cell = cell.NextSibling {
					if cell.Type == xhtml.ElementNode && !shouldStripNode(cell) {
						ctag := strings.ToLower(cell.Data)
						if ctag == "th" || ctag == "td" {
							txt := r.renderInline(cell)
							txt = strings.ReplaceAll(txt, "|", `\|`)
							row = append(row, txt)
						}
					}
				}
				if hasNonEmptyCell(row) {
					rows = append(rows, row)
				}
			case "thead", "tbody", "tfoot":
				collectRows(c)
			}
		}
	}
	collectRows(table)

	if len(rows) == 0 {
		return
	}
	maxCols := 0
	for _, row := range rows {
		if len(row) > maxCols {
			maxCols = len(row)
		}
	}
	if maxCols == 0 {
		return
	}

	r.ensureBlankLine()
	writeRow := func(cells []string) {
		r.buf.WriteByte('|')
		for i := 0; i < maxCols; i++ {
			cell := ""
			if i < len(cells) {
				cell = cells[i]
			}
			r.buf.WriteByte(' ')
			r.buf.WriteString(cell)
			r.buf.WriteString(" |")
		}
		r.buf.WriteByte('\n')
	}

	writeRow(rows[0])
	r.buf.WriteByte('|')
	for i := 0; i < maxCols; i++ {
		r.buf.WriteString(" --- |")
	}
	r.buf.WriteByte('\n')
	for _, row := range rows[1:] {
		writeRow(row)
	}
}

func (r *mdRenderer) renderLink(n *xhtml.Node) {
	sub := &mdRenderer{base: r.base, listDepth: r.listDepth, inLink: true}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		sub.renderNode(c)
	}
	text := collapseInlineMultiline(sub.buf.String())
	if text == "" {
		return
	}
	href := strings.TrimSpace(getAttr(n, "href"))
	resolved := resolveAbsoluteURL(r.base, href)
	if resolved == "" {
		r.buf.WriteString(text)
		return
	}
	escapedText := strings.ReplaceAll(text, "]", `\]`)
	r.buf.WriteString("[" + escapedText + "](" + resolved + ")")
}

func (r *mdRenderer) renderImage(n *xhtml.Node) {
	alt := collapseSpaces(getAttr(n, "alt"))
	if r.inLink {
		if alt != "" {
			r.buf.WriteString(alt)
		}
		return
	}
	src := resolveAbsoluteURL(r.base, getAttr(n, "src"))
	if alt != "" && src != "" {
		r.buf.WriteString("![" + strings.ReplaceAll(alt, "]", `\]`) + "](" + src + ")")
	} else if alt != "" {
		r.buf.WriteString(alt)
	}
}

// --- Helpers ---

func resolveAbsoluteURL(base *url.URL, rawHref string) string {
	rawHref = strings.TrimSpace(rawHref)
	if rawHref == "" || strings.HasPrefix(rawHref, "#") {
		return ""
	}
	lower := strings.ToLower(rawHref)
	if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "data:") || strings.HasPrefix(lower, "vbscript:") {
		return ""
	}
	u, err := url.Parse(rawHref)
	if err != nil {
		return ""
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	if u.Host == "" {
		return ""
	}
	return u.String()
}

func getAttr(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func collectRawText(n *xhtml.Node) string {
	var b strings.Builder
	var walk func(*xhtml.Node)
	walk = func(cur *xhtml.Node) {
		if cur.Type == xhtml.TextNode {
			b.WriteString(cur.Data)
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func detectCodeLang(classAttr string) string {
	for _, tok := range strings.Fields(classAttr) {
		lower := strings.ToLower(tok)
		if strings.HasPrefix(lower, "language-") {
			return strings.TrimPrefix(lower, "language-")
		}
		if strings.HasPrefix(lower, "lang-") {
			return strings.TrimPrefix(lower, "lang-")
		}
	}
	return ""
}

func hasNonEmptyCell(cells []string) bool {
	for _, c := range cells {
		if strings.TrimSpace(c) != "" {
			return true
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func collapseInlineSpacePreserveEdges(s string) string {
	if s == "" {
		return ""
	}
	leadSpace := len(s) > 0 && isASCIIOrUnicodeSpace(s[0])
	trailSpace := len(s) > 0 && isASCIIOrUnicodeSpace(s[len(s)-1])
	core := strings.Join(strings.Fields(s), " ")
	if core == "" {
		if leadSpace || trailSpace {
			return " "
		}
		return ""
	}
	if leadSpace {
		core = " " + core
	}
	if trailSpace {
		core = core + " "
	}
	return core
}

func isASCIIOrUnicodeSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v'
}

func collapseInlineMultiline(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func finalizeMarkdown(in string) string {
	lines := strings.Split(strings.ReplaceAll(in, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	fenceMarker := ""
	blankRun := 0

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "````")) {
			inFence = true
			if strings.HasPrefix(trimmed, "````") {
				fenceMarker = "````"
			} else {
				fenceMarker = "```"
			}
			blankRun = 0
			out = append(out, trimmed)
			continue
		}
		if inFence {
			out = append(out, line)
			if trimmed == fenceMarker {
				inFence = false
				fenceMarker = ""
			}
			continue
		}

		cleanLine := strings.TrimRight(line, " \t")
		if strings.TrimSpace(cleanLine) == "" {
			blankRun++
			if blankRun <= 1 {
				out = append(out, "")
			}
			continue
		}
		blankRun = 0
		out = append(out, cleanLine)
	}

	return strings.TrimSpace(strings.Join(out, "\n"))
}
