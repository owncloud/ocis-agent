package skills

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

const useDescription = "Switch to one of the skills listed in the instructions. Returns the skill's instructions. " +
	"Use it only when the user's request matches a skill. Afterwards only the skill's tools are available."

var useSchema = json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"the skill's name"}},"required":["name"],"additionalProperties":false}`)

// UseSpec describes the skills.use tool to the model. The runner handles
// the call itself: it is not part of the tool registry.
func UseSpec() (name, description string, schema json.RawMessage) {
	return store.SkillsUseTool, useDescription, bytes.Clone(useSchema)
}

// ErrBadUse refuses malformed skills.use arguments.
var ErrBadUse = errors.New("the arguments must be {\"name\": \"<skill>\"}")

// ParseUse reads the arguments of a skills.use call strictly (one object
// with exactly the key "name", no duplicate or case-variant keys) and
// returns the skill name, which has a valid shape.
func ParseUse(raw string) (string, error) {
	canon, err := tools.Canonicalize(json.RawMessage(raw))
	if err != nil {
		return "", ErrBadUse
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(canon, &m) != nil || len(m) != 1 {
		return "", ErrBadUse
	}
	var name string
	if v, ok := m["name"]; !ok || json.Unmarshal(v, &name) != nil || !store.ValidSkillName(name) {
		return "", ErrBadUse
	}
	return name, nil
}
