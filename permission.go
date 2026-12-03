package acp

import "fmt"

// permissionOptions is the set of option identifiers one request offered. It is
// taken before sending or showing the request, so a later edit cannot change
// the set of eligible answers.
type permissionOptions map[PermissionOptionID]struct{}

func newPermissionOptions(options []PermissionOption) (permissionOptions, error) {
	offered := make(permissionOptions, len(options))
	for _, option := range options {
		if _, duplicate := offered[option.OptionID]; duplicate {
			return nil, fmt.Errorf("acp: permission option %q is offered more than once", option.OptionID)
		}
		offered[option.OptionID] = struct{}{}
	}
	return offered, nil
}

// check refuses an outcome selecting an option that was not offered.
func (o permissionOptions) check(outcome RequestPermissionOutcome) error {
	selected, ok := outcome.(*SelectedPermissionOutcome)
	if !ok || selected == nil {
		return nil
	}
	if _, offered := o[selected.OptionID]; !offered {
		return fmt.Errorf("acp: permission outcome selects option %q that was not offered", selected.OptionID)
	}
	return nil
}
