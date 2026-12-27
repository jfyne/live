package observer

import (
	"fmt"
	"html"
	"html/template"
	"strings"
	"time"
)

// SparklineSVG renders an inline SVG sparkline with a soft translucent fill.
// Values are strictly formatted as numeric coordinates so output is safe HTML.
func SparklineSVG(values []float64, color string) template.HTML {
	const (
		width  = 240.0
		height = 56.0
		padY   = 5.0
	)
	if color == "" {
		color = "#38bdf8"
	}
	safeColor := html.EscapeString(color)

	if len(values) == 0 {
		return template.HTML(fmt.Sprintf(
			`<svg viewBox="0 0 %.0f %.0f" class="sparkline" aria-hidden="true"><line x1="0" y1="%.1f" x2="%.0f" y2="%.1f" stroke="%s" stroke-opacity="0.35" stroke-width="1.5" stroke-dasharray="4 4"></line></svg>`,
			width, height, height-padY, width, height-padY, safeColor,
		))
	}

	minV, maxV := values[0], values[0]
	for _, v := range values[1:] {
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
	}
	span := maxV - minV
	if span == 0 {
		span = 1
	}

	var line strings.Builder
	var area strings.Builder
	usableH := height - 2*padY
	step := width
	if len(values) > 1 {
		step = width / float64(len(values)-1)
	}

	firstY := height - padY - ((values[0]-minV)/span)*usableH
	if maxV == minV {
		firstY = height / 2
	}
	fmt.Fprintf(&area, "0.0,%.1f", height)

	for i, v := range values {
		x := float64(i) * step
		y := height - padY - ((v-minV)/span)*usableH
		if maxV == minV {
			y = height / 2
		}
		if i > 0 {
			line.WriteByte(' ')
		}
		fmt.Fprintf(&line, "%.1f,%.1f", x, y)
		fmt.Fprintf(&area, " %.1f,%.1f", x, y)
	}
	lastX := float64(len(values)-1) * step
	if len(values) == 1 {
		fmt.Fprintf(&line, " %.1f,%.1f", width, firstY)
		fmt.Fprintf(&area, " %.1f,%.1f", width, firstY)
		lastX = width
	}
	fmt.Fprintf(&area, " %.1f,%.1f", lastX, height)

	return template.HTML(fmt.Sprintf(
		`<svg viewBox="0 0 %.0f %.0f" class="sparkline" preserveAspectRatio="none" aria-hidden="true"><polygon points="%s" fill="%s" fill-opacity="0.16"></polygon><polyline points="%s" fill="none" stroke="%s" stroke-width="2" stroke-linejoin="round" stroke-linecap="round"></polyline></svg>`,
		width, height, area.String(), safeColor, line.String(), safeColor,
	))
}

// MemoryBarSVG renders a stacked horizontal SVG bar breaking down Go runtime memory.
func MemoryBarSVG(heapInuse, heapIdle, stackInuse, otherSys uint64) template.HTML {
	const width = 400.0
	const height = 16.0
	total := float64(heapInuse + heapIdle + stackInuse + otherSys)
	if total <= 0 {
		return template.HTML(`<svg viewBox="0 0 400 16" class="membar" aria-hidden="true"><rect x="0" y="0" width="400" height="16" rx="4" fill="#1e293b"></rect></svg>`)
	}
	segs := []struct {
		val   uint64
		color string
	}{
		{heapInuse, "#38bdf8"},
		{heapIdle, "#0ea5e9"},
		{stackInuse, "#a78bfa"},
		{otherSys, "#475569"},
	}
	var sb strings.Builder
	sb.WriteString(`<svg viewBox="0 0 400 16" class="membar" preserveAspectRatio="none" aria-hidden="true"><rect x="0" y="0" width="400" height="16" fill="#1e293b"></rect>`)
	x := 0.0
	for i, seg := range segs {
		w := (float64(seg.val) / total) * width
		if w <= 0 {
			continue
		}
		opacity := "1"
		if i == 1 {
			opacity = "0.45"
		}
		fmt.Fprintf(&sb, `<rect x="%.2f" y="0" width="%.2f" height="%.0f" fill="%s" fill-opacity="%s"></rect>`, x, w, height, seg.color, opacity)
		x += w
	}
	sb.WriteString(`</svg>`)
	return template.HTML(sb.String())
}

func formatBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func formatSignedBytes(b int64) string {
	if b < 0 {
		return "-" + formatBytes(uint64(-b))
	}
	return formatBytes(uint64(b))
}

func formatDuration(d time.Duration) string {
	switch {
	case d <= 0:
		return "0µs"
	case d < time.Millisecond:
		return fmt.Sprintf("%dµs", d.Microseconds())
	case d < time.Second:
		return fmt.Sprintf("%.1fms", float64(d.Microseconds())/1000.0)
	default:
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
}

func formatUptime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int64(d.Seconds())
	days := secs / 86400
	hrs := (secs % 86400) / 3600
	mins := (secs % 3600) / 60
	rem := secs % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, hrs, mins)
	case hrs > 0:
		return fmt.Sprintf("%dh %dm %ds", hrs, mins, rem)
	case mins > 0:
		return fmt.Sprintf("%dm %ds", mins, rem)
	default:
		return fmt.Sprintf("%ds", rem)
	}
}

func formatPercent(f float64) string {
	return fmt.Sprintf("%.2f%%", f*100)
}
