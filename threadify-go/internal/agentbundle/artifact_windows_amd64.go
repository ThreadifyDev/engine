// The agent contains a native tool built for this target.
package agentbundle

import _ "embed"

//go:embed assets/agent-windows-amd64.tar.gz
var artifact []byte
