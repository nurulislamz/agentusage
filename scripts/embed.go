package scripts

import _ "embed"

// BoxSh is scripts/box.sh: installed as agent-box, agy-box or codex-box it
// makes, lists, removes and launches boxes, by the name it runs under.
//
//go:embed box.sh
var BoxSh []byte
