// Command freesided serves the local control plane. Agent execution is disabled
// until a driver is selected; the permanent fake is an explicit demo/test mode.
//
// Two GitHub facts shape prelaunch's issue read. GitHub answers 404, not
// a 200 with the pull request, when an installation token granted issues
// but not pull requests reads a number that names a pull request, so
// prelaunch reports such a target as not found. GitHub caps an issue body at 65536 characters, so
// prelaunch reads the answer under a larger byte bound and never truncates
// a real issue.
package main
