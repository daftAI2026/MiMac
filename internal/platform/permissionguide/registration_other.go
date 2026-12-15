//go:build !darwin

package permissionguide

import "context"

func PrepareRegistrationRepair(context.Context, string, RegistrationService) (*RegistrationRepairProof, error) {
	return nil, nil
}

func RepairRegistration(context.Context, *RegistrationRepairProof, RegistrationAccess) (bool, error) {
	return false, nil
}

func DiscardRegistrationRepairProof(*RegistrationRepairProof) {}

func CanProbeOwnRegistration(RegistrationService) bool { return false }
