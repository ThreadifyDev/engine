// The agent contains a native tool built for this target.
package agentbundle

import _ "embed"

//go:embed assets/agent-darwin-arm64.tar.gz
var artifact []byte
