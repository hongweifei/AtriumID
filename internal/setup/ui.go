// Package setup provides deployment planning, provisioning and the browser installer.
package setup

import _ "embed"

//go:embed ui/index.html
var indexHTML string

//go:embed ui/style.css
var styleCSS string

//go:embed ui/app.js
var appJS string
