package plugin

import "encoding/json"

type persistedPluginState struct {
	Enabled bool           `json:"enabled"`
	Install InstallOptions `json:"install"`
}

type registrationState struct {
	Plugins map[string]persistedPluginState `json:"plugins"`
}

func parseRegistrationState(raw []byte) (registrationState, error) {
	var state registrationState
	err := json.Unmarshal(raw, &state)
	if state.Plugins == nil {
		state.Plugins = map[string]persistedPluginState{}
	}
	return state, err
}

func marshalRegistrationState(state registrationState) ([]byte, error) {
	return json.Marshal(state)
}
