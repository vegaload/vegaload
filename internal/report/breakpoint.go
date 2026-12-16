package report

import (
	"fmt"
	"html"
	"strings"
	"time"
)

// breakpointHeadline is the one sentence a reader wants first: what the
// application held and where it gave way.
func breakpointHeadline(b *BreakpointResult) string {
	switch {
	case b.Survived != nil && b.Broke != nil:
		return fmt.Sprintf("Survived %d VUs at %.1f RPS (peak %.1f RPS, %d requests). Broke at %d VUs: %s.",
			b.Survived.VUs, b.Survived.RPS, b.Survived.PeakRPS, b.Survived.Requests, b.Broke.VUs, b.BrokeBecause)
	case b.Broke != nil:
		return fmt.Sprintf("Broke on the first step, at %d VUs: %s.", b.Broke.VUs, b.BrokeBecause)
	case b.Survived != nil:
		return fmt.Sprintf("No breaking point found: survived %d VUs at %.1f RPS (peak %.1f RPS, %d requests). Raise the VU limit to go further.",
			b.Survived.VUs, b.Survived.RPS, b.Survived.PeakRPS, b.Survived.Requests)
	}
	return "The run stopped before the first step finished, so no step was judged."
}

func breakpointSection(res *Result) string {
	br := res.Breakpoint
	if br == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("<section class=\"breakpoint\">\n<h2>Breakpoint</h2>\n")
	fmt.Fprintf(&b, "<p>%s</p>\n", html.EscapeString(breakpointHeadline(br)))
	fmt.Fprintf(&b, "<p>A step is broken above %.1f%% errors or a p95 of %s.</p>\n", br.MaxErrorRate*100, br.MaxP95)
	b.WriteString("<table>\n<tr><th>result</th><th>step</th><th>VUs</th><th>requests</th><th>RPS</th><th>error rate</th><th>p95</th></tr>\n")
	for _, s := range br.Steps {
		word, cls := "OK", "pass"
		if s.Broken {
			word, cls = "BROKEN", "fail"
		}
		fmt.Fprintf(&b, "<tr><td><span class=\"badge %s\">%s</span></td><td>%d</td><td>%d</td><td>%d</td><td>%.1f</td><td>%.2f%%</td><td>%s</td></tr>\n",
			cls, word, s.Step, s.VUs, s.Requests, s.RPS, s.ErrorRate*100, s.P95.Round(time.Microsecond))
	}
	b.WriteString("</table>\n</section>\n")
	return b.String()
}

func breakpointMarkdown(res *Result) string {
	br := res.Breakpoint
	if br == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n### Breakpoint\n\n%s\n\n| Result | Step | VUs | Requests | RPS | Error rate | p95 |\n|---|---:|---:|---:|---:|---:|---:|\n", mdCell(breakpointHeadline(br)))
	for _, s := range br.Steps {
		word := "OK"
		if s.Broken {
			word = "BROKEN"
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %.1f | %.2f%% | %s |\n", word, s.Step, s.VUs, s.Requests, s.RPS, s.ErrorRate*100, s.P95.Round(time.Microsecond))
	}
	return b.String()
}
