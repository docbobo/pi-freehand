module example.com/freehand-ui

go 1.26

// PiG resolves this requirement to the version-matched staged SDK at build time.
require github.com/Pi-in-Go/PiG/extensions/sdk v0.0.0

require example.com/freehand-transcript v0.0.0

replace example.com/freehand-transcript => ../freehand-transcript
