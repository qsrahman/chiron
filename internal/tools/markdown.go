package tools

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/base"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/commonmark"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/table"
	"github.com/PuerkitoBio/goquery"
)

// pageFurniture is what a page is built around rather than made of, and what it hides.
const pageFurniture = `nav, footer, aside, script, style, noscript, template, dialog, svg, iframe,
	[role=navigation], [role=contentinfo], [role=complementary], [role=search], [hidden], [aria-hidden=true]`

var hiddenStyle = regexp.MustCompile(`(?i)display\s*:\s*none|visibility\s*:\s*hidden`)

// htmlToMarkdown is the content of a page as markdown, with its links made absolute: a model cannot follow "/about",
// and does not know where it was. The content is <main>, or the only <article>, or else the body.
func htmlToMarkdown(source string, address *url.URL) (string, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(source))
	if err != nil { // a page nested too deeply is one such
		return "", fmt.Errorf("reading the page: %w", err)
	}
	title := strings.TrimSpace(doc.Find("head title").First().Text())
	from := address // what relative links start at
	if href, ok := doc.Find("base[href]").First().Attr("href"); ok {
		if u, err := address.Parse(href); err == nil {
			from = u
		}
	}

	doc.Find(pageFurniture).Not("html, body, main").Remove()
	doc.Find("[style]").Not("html, body, main").FilterFunction(func(_ int, s *goquery.Selection) bool {
		return hiddenStyle.MatchString(s.AttrOr("style", ""))
	}).Remove()
	// A picture written into the page is only noise to a model.
	doc.Find(`img[src^="data:"]`).Remove()

	content := doc.Find("main, [role=main]").First()
	if articles := doc.Find("article"); content.Length() == 0 && articles.Length() == 1 {
		content = articles
	}
	if content.Length() == 0 {
		content = doc.Find("body")
	}
	for _, attribute := range []string{"href", "src"} {
		content.Find("[" + attribute + "]").Each(func(_ int, s *goquery.Selection) {
			// A link that cannot be parsed stays as it is: one bad link must not lose the page.
			if u, err := from.Parse(s.AttrOr(attribute, "")); err == nil {
				s.SetAttr(attribute, u.String())
			}
		})
	}
	if content.Length() == 0 {
		return "", errNoContent
	}

	conv := converter.NewConverter(converter.WithPlugins(base.NewBasePlugin(), commonmark.NewCommonmarkPlugin(), table.NewTablePlugin()))
	out, err := conv.ConvertNode(content.Nodes[0])
	if err != nil {
		return "", fmt.Errorf("converting the page: %w", err)
	}
	markdown := strings.TrimSpace(string(out))
	if markdown == "" {
		return "", errNoContent
	}
	// A page that does not name itself in its first line gets its title as a heading.
	first, _, _ := strings.Cut(markdown, "\n")
	if a, b := words(first), words(title); b != "" && (a == "" || !strings.Contains(a, b) && !strings.Contains(b, a)) {
		markdown = "# " + title + "\n\n" + markdown
	}
	return markdown, nil
}

var errNoContent = errors.New("the page has no readable content: it may build itself with JavaScript, which is not run")

// words is the letters and digits of a text, in lower case, with one space between the runs.
func words(text string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
}
