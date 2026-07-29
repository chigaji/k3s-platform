// Package state implements onboarding.StateStore, ServiceIndex, and
// LeaseManager with ConfigMaps and coordination Leases in platform-system.
// It never persists Kubernetes Secret data or generated credentials.
package state
