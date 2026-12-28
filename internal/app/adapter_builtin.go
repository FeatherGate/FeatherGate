package app

// Registration, provider validation and automatic probing use the same list.
// Order matters: the first successful catalog probe wins. Constructors keep
// each registry independent, including registries injected by tests.
var builtinProtocols = [...]struct {
	name       string
	newAdapter func() Adapter
}{
	{ProtocolOpenAI, NewOpenAIAdapter},
	{ProtocolAnthropic, NewAnthropicAdapter},
	{ProtocolGemini, NewGeminiAdapter},
}

// NewBuiltinAdapterRegistry constructs the production set of chat adapters.
func NewBuiltinAdapterRegistry() *AdapterRegistry {
	adapters := make([]Adapter, len(builtinProtocols))
	for i, protocol := range builtinProtocols {
		adapters[i] = protocol.newAdapter()
	}
	return NewAdapterRegistry(adapters...)
}

func builtinProtocolNames() []string {
	names := make([]string, len(builtinProtocols))
	for i, protocol := range builtinProtocols {
		names[i] = protocol.name
	}
	return names
}

func isBuiltinProtocol(name string) bool {
	for _, protocol := range builtinProtocols {
		if name == protocol.name {
			return true
		}
	}
	return false
}
