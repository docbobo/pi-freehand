package freehand

import _ "embed"

// embeddedPrompt is the FreeHand prompt compiled into the extension. A Piglet
// Binary carries its extensions but not the rig's .pig/freehand directory, so
// without this copy the harness sees no project prompt on another machine and
// stays inactive: no FreeHand UI and no footer, even though the baked system
// prompt still loads.
//
//go:embed assets/prompt.md
var embeddedPrompt []byte
