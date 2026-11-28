//go:build integration

package git

// These aliases expose concrete command adapters only to tests.
type NativeWorktreeCommands = nativeWorktreeCommands
type NativeInspectionCommands = nativeInspectionCommands
type NativeRevisionCommands = nativeRevisionCommands
type NativePublicationCommands = nativePublicationCommands
