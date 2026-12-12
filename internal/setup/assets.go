// Package setup provides deployment planning, provisioning and the browser installer.
package setup

import _ "embed"

//go:embed templates/index.html
var indexHTML string

//go:embed assets/installer.css
var styleCSS string

//go:embed assets/installer.js
var appJS string
