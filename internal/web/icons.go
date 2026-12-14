package web

import (
	"html/template"
	"strings"
)

// iconPaths holds the 24×24 stroke icons the UI uses (heroicons-shaped,
// redrawn to keep the binary small and consistent).
var iconPaths = map[string]string{
	"home":           `<path d="M4 10.7 12 4l8 6.7V20a1 1 0 0 1-1 1h-4.5v-6h-5v6H5a1 1 0 0 1-1-1z"/>`,
	"sync":           `<path d="M4.5 10a7.5 7.5 0 0 1 12.9-4.2M19.5 14a7.5 7.5 0 0 1-12.9 4.2"/><path d="M17.5 2.8v3.4h-3.4M6.5 21.2v-3.4h3.4"/>`,
	"list":           `<path d="M8 6h12M8 12h12M8 18h12"/><circle cx="4" cy="6" r="1"/><circle cx="4" cy="12" r="1"/><circle cx="4" cy="18" r="1"/>`,
	"server":         `<rect x="3" y="4" width="18" height="7" rx="1.5"/><rect x="3" y="13" width="18" height="7" rx="1.5"/><path d="M7 7.5h.01M7 16.5h.01"/>`,
	"calendar":       `<rect x="3" y="5" width="18" height="16" rx="2"/><path d="M8 3v4M16 3v4M3 11h18"/>`,
	"cog":            `<circle cx="12" cy="12" r="3.2"/><path d="M12 3v2.2M12 18.8V21M3 12h2.2M18.8 12H21M5.6 5.6l1.6 1.6M16.8 16.8l1.6 1.6M18.4 5.6l-1.6 1.6M7.2 16.8l-1.6 1.6"/>`,
	"users":          `<circle cx="9" cy="8" r="3.4"/><path d="M3 20c0-3.3 2.7-5.5 6-5.5s6 2.2 6 5.5"/><path d="M16 5.2a3.4 3.4 0 0 1 0 6.6M17.5 14.9c2.1.6 3.5 2.3 3.5 5.1"/>`,
	"key":            `<circle cx="8" cy="12" r="4"/><path d="M12 12h9M17.5 12v4M20.5 12v3"/>`,
	"bolt":           `<path d="M13 2 4.5 13.5H11l-1 8.5 8.5-11.5H12z"/>`,
	"bell":           `<path d="M6 9a6 6 0 0 1 12 0c0 4 1.5 5.5 1.5 5.5h-15S6 13 6 9z"/><path d="M10 18a2 2 0 0 0 4 0"/>`,
	"doc":            `<path d="M6 3h7l5 5v13H6z"/><path d="M13 3v5h5M9 13h6M9 17h4"/>`,
	"logout":         `<path d="M14 4H6a1 1 0 0 0-1 1v14a1 1 0 0 0 1 1h8"/><path d="M17 8l4 4-4 4M10 12h11"/>`,
	"plus":           `<path d="M12 5v14M5 12h14"/>`,
	"play":           `<path d="M7 4.5 19 12 7 19.5z"/>`,
	"pencil":         `<path d="M4 20h4l10.5-10.5a2.1 2.1 0 0 0-3-3L5 17z"/><path d="M14.5 6.5l3 3"/>`,
	"trash":          `<path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/><path d="M10 11v5M14 11v5"/>`,
	"refresh":        `<path d="M20 11a8 8 0 1 0-2.3 5.7"/><path d="M20 4v7h-7"/>`,
	"copy":           `<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M15 6V5a1 1 0 0 0-1-1H5a1 1 0 0 0-1 1v9a1 1 0 0 0 1 1h1"/>`,
	"external":       `<path d="M14 4h6v6M20 4l-8 8"/><path d="M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5"/>`,
	"check":          `<path d="M4.5 12.5 9 17l10.5-10.5"/>`,
	"x":              `<path d="M6 6l12 12M18 6 6 18"/>`,
	"alert":          `<path d="M12 4 2.7 20h18.6z"/><path d="M12 10v4M12 17h.01"/>`,
	"info":           `<circle cx="12" cy="12" r="9"/><path d="M12 11v6M12 8h.01"/>`,
	"chevron-down":   `<path d="M6 9.5 12 15l6-5.5"/>`,
	"chevron-left":   `<path d="M14.5 6 9 12l5.5 6"/>`,
	"chevron-right":  `<path d="M9.5 6 15 12l-5.5 6"/>`,
	"menu":           `<path d="M4 7h16M4 12h16M4 17h16"/>`,
	"sun":            `<circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M2 12h2M20 12h2M5 5l1.5 1.5M17.5 17.5 19 19M19 5l-1.5 1.5M6.5 17.5 5 19"/>`,
	"moon":           `<path d="M20 14.5A8.5 8.5 0 0 1 9.5 4a8.5 8.5 0 1 0 10.5 10.5z"/>`,
	"search":         `<circle cx="11" cy="11" r="6.5"/><path d="M16 16l4.5 4.5"/>`,
	"download":       `<path d="M12 4v10M8 10.5l4 4 4-4M4 19h16"/>`,
	"eye":            `<path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12z"/><circle cx="12" cy="12" r="3"/>`,
	"shield":         `<path d="M12 3l7 3v6c0 4.5-3 7.6-7 9-4-1.4-7-4.5-7-9V6z"/><path d="M9 12l2 2 4-4"/>`,
	"clock":          `<circle cx="12" cy="12" r="8.5"/><path d="M12 7v5.5l4 2"/>`,
	"folder":         `<path d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4l2 2.5H19.5A1.5 1.5 0 0 1 21 9v9a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 18z"/>`,
	"arrow-right":    `<path d="M4 12h15M14 6.5l5.5 5.5L14 17.5"/>`,
	"arrow-left":     `<path d="M20 12H5M10 6.5 4.5 12 10 17.5"/>`,
	"filter":         `<path d="M3 5h18l-7 8v6l-4 2v-8z"/>`,
	"dots":           `<circle cx="12" cy="5" r="1.4"/><circle cx="12" cy="12" r="1.4"/><circle cx="12" cy="19" r="1.4"/>`,
	"pause":          `<path d="M9 4v16M15 4v16"/>`,
	"lock":           `<rect x="4" y="10" width="16" height="11" rx="2"/><path d="M8 10V7a4 4 0 0 1 8 0v3"/>`,
	"history":        `<path d="M3 12a9 9 0 1 0 3-6.7"/><path d="M3 4v5h5"/><path d="M12 8v4.5l3.5 2"/>`,
	"terminal":       `<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M7 9l3 3-3 3M13 15h4"/>`,
	"arrow-up-right": `<path d="M7 17 17 7M9 7h8v8"/>`,
}

// icon renders one SVG icon by name.
func icon(name string) template.HTML {
	path, ok := iconPaths[name]
	if !ok {
		path = iconPaths["info"]
	}
	return template.HTML(`<svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">` + path + `</svg>`)
}

// logo is the brand mark: two stacked trays with sync arrows and the
// cyan→purple gradient of the wordmark.
func logo() template.HTML {
	return template.HTML(strings.TrimSpace(`
<svg viewBox="0 0 100 100" xmlns="http://www.w3.org/2000/svg" aria-hidden="true">
  <defs>
    <linearGradient id="fb-top" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%" stop-color="#22d3ee"/><stop offset="55%" stop-color="#a855f7"/><stop offset="100%" stop-color="#1b1030"/>
    </linearGradient>
    <linearGradient id="fb-mid" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%" stop-color="#0e9fbd"/><stop offset="55%" stop-color="#7c3aed"/><stop offset="100%" stop-color="#150d26"/>
    </linearGradient>
    <linearGradient id="fb-bot" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%" stop-color="#0b6f86"/><stop offset="55%" stop-color="#5b21b6"/><stop offset="100%" stop-color="#0d0918"/>
    </linearGradient>
  </defs>
  <path d="M50 14 86 30 50 46 14 30z" fill="url(#fb-top)"/>
  <path d="M14 30v14l36 16 36-16V30L50 46z" fill="url(#fb-mid)" opacity="0.85"/>
  <path d="M14 50v14l36 16 36-16V50L50 66z" fill="url(#fb-bot)" opacity="0.9"/>
  <path d="M34 62h24" stroke="#e8f8ff" stroke-width="4" stroke-linecap="round" opacity="0.9"/>
  <path d="M62 55l6 7-6 7" stroke="#e8f8ff" stroke-width="4" stroke-linecap="round" stroke-linejoin="round" fill="none" opacity="0.9"/>
</svg>`))
}
