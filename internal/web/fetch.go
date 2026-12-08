package web

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
)

// Fetch reading bounds.
const (
	fetchUserAgent = "Mozilla/5.0 (compatible; ksh/1.0)"
	fetchAccept    = "text/html,application/xhtml+xml,application/xml;q=0.9,text/plain;q=0.8,*/*;q=0.5"
	// maxFetchBodyBytes bounds what one response body may occupy in memory.
	maxFetchBodyBytes = 8 << 20
	// maxFetchRedirects bounds the redirect chain of one fetch.
	maxFetchRedirects = 10
	// spillFileName is the file a truncated page is saved under.
	spillFileName = "content.txt"
)

// binaryContentTypePrefixes are the bodies a text reader must not return.
var binaryContentTypePrefixes = []string{"image/", "video/", "audio/"}

// HTML-to-text patterns, in the order the pipeline applies them.
var (
	scriptBlock     = regexp.MustCompile(`(?is)<script[\s\S]*?</script>`)
	styleBlock      = regexp.MustCompile(`(?is)<style[\s\S]*?</style>`)
	noscriptBlock   = regexp.MustCompile(`(?is)<noscript[\s\S]*?</noscript>`)
	blockCloser     = regexp.MustCompile(`(?is)</(p|div|h[1-6]|li|tr|blockquote|pre|section|article|header|footer|nav|details|summary)>`)
	selfClosingBR   = regexp.MustCompile(`(?is)<br\s*\/?>`)
	remainingTag    = regexp.MustCompile(`<[^>]+>`)
	titleTag        = regexp.MustCompile(`(?is)<title[^>]*>([\s\S]*?)</title>`)
	horizontalSpace = regexp.MustCompile(`[ \t]+`)
	blankLineRun    = regexp.MustCompile(`\n{3,}`)
)

// FetchResponse is one fetched page with the tags stripped out of HTML.
type FetchResponse struct {
	Text        string
	Title       string
	ContentType string
	TotalLines  int
	TotalBytes  int
}

// Fetch reads an http(s) URL and returns its text. HTML becomes text with the
// tags stripped; raw asks for the response body as it arrived.
func (s *Service) Fetch(ctx context.Context, rawURL string, raw bool) (FetchResponse, error) {
	// The guard is the model-facing entry point; the service method is also
	// called with the user's own endpoints, which may be local.
	target, err := CheckURL(rawURL)
	if err != nil {
		return FetchResponse{}, err
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return FetchResponse{}, fmt.Errorf("building fetch request: %w", err)
	}
	request.Header.Set("User-Agent", fetchUserAgent)
	request.Header.Set("Accept", fetchAccept)

	response, err := s.fetchClient().Do(request)
	if err != nil {
		return FetchResponse{}, fmt.Errorf("fetching %s: %w", target, err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode < 200 || response.StatusCode > 299 {
		return FetchResponse{}, fmt.Errorf("HTTP %d for %s", response.StatusCode, target)
	}

	contentType := response.Header.Get("Content-Type")
	if isBinaryContentType(contentType) {
		return FetchResponse{}, fmt.Errorf("unsupported content type: %s: the web fetch tool supports text pages only", contentType)
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxFetchBodyBytes))
	if err != nil {
		return FetchResponse{}, fmt.Errorf("reading %s: %w", target, err)
	}

	out := FetchResponse{ContentType: contentType}
	text := string(body)
	if !raw && isHTMLContentType(contentType) {
		out.Title = ExtractTitle(text)
		text = HTMLToText(text)
	}
	out.Text = text
	out.TotalLines = CountLines(text)
	out.TotalBytes = len(text)

	return out, nil
}

// fetchClient returns the shared client with one extra rule: a redirect that
// lands on a private host is refused. The first URL is guarded by CheckURL;
// without this a public page could redirect the fetch into the local network.
func (s *Service) fetchClient() *http.Client {
	guarded := *s.client
	guarded.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) >= maxFetchRedirects {
			return fmt.Errorf("too many redirects")
		}
		if host := request.URL.Hostname(); isPrivateHost(host) {
			return fmt.Errorf("redirect to a private/loopback address: %s", host)
		}

		return nil
	}

	return &guarded
}

// isHTMLContentType reports a content type the tag stripper should run on.
func isHTMLContentType(contentType string) bool {
	return strings.Contains(contentType, "text/html")
}

// isBinaryContentType reports a content type no text reader can render.
func isBinaryContentType(contentType string) bool {
	for _, prefix := range binaryContentTypePrefixes {
		if strings.Contains(contentType, prefix) {
			return true
		}
	}

	return false
}

// HTMLToText reduces a page to readable text: non-content blocks are dropped,
// block boundaries become line breaks, the rest of the tags and the entities
// are resolved, and whitespace runs collapse.
func HTMLToText(page string) string {
	text := scriptBlock.ReplaceAllString(page, "")
	text = styleBlock.ReplaceAllString(text, "")
	text = noscriptBlock.ReplaceAllString(text, "")
	text = blockCloser.ReplaceAllString(text, "\n")
	text = selfClosingBR.ReplaceAllString(text, "\n")
	text = remainingTag.ReplaceAllString(text, " ")
	text = html.UnescapeString(text)
	text = horizontalSpace.ReplaceAllString(text, " ")
	text = blankLineRun.ReplaceAllString(text, "\n\n")

	return strings.TrimSpace(text)
}

// ExtractTitle returns the text of the title element, if the page has one.
func ExtractTitle(page string) string {
	match := titleTag.FindStringSubmatch(page)
	if match == nil {
		return ""
	}

	return strings.TrimSpace(remainingTag.ReplaceAllString(match[1], ""))
}

// TruncateHead cuts text to the line and byte bounds and reports the cut.
func TruncateHead(text string, maxLines, maxBytes int) (head string, lines, bytes int, truncated bool) {
	all := strings.Split(text, "\n")
	kept := text
	truncated = maxLines > 0 && len(all) > maxLines
	if truncated {
		kept = strings.Join(all[:maxLines], "\n")
	}
	if maxBytes > 0 && len(kept) > maxBytes {
		kept = kept[:maxBytes]
		truncated = true
	}
	if !truncated {
		return text, len(all), len(text), false
	}

	return kept, CountLines(kept), len(kept), true
}

// CountLines counts the lines of a text block.
func CountLines(text string) int {
	if text == "" {
		return 0
	}

	return strings.Count(text, "\n") + 1
}

// Spill writes fetched text to a file the read tool can open and returns its
// path: the overflow of a truncated page has to stay reachable.
func Spill(text string) (string, error) {
	dir, err := os.MkdirTemp("", "ksh-fetch-")
	if err != nil {
		return "", fmt.Errorf("creating a spillover directory: %w", err)
	}

	path := dir + string(os.PathSeparator) + spillFileName
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return "", fmt.Errorf("writing the spillover file: %w", err)
	}

	return path, nil
}

// FormatSize renders a byte count the way a tool report reads.
func FormatSize(bytes int) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}

	return fmt.Sprintf("%.1f KB", float64(bytes)/float64(unit))
}
