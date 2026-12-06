// Command freeside-image-build runs `container build` with RUN-step egress
// routed through an ephemeral host-side build proxy, so an image build does
// not depend on vmnet guest NAT (which a host VPN can break; see
// internal/buildproxy). The proxy starts before the build and stops when it
// exits. Everything after `--` is passed to `container build` unchanged:
//
//	freeside-image-build -- --tag name:local ./context
//
// The scripts/build-*-image.sh builders call this when the operator has not
// supplied their own HTTPS_PROXY. All logic lives in internal/buildproxy and
// ward's runtime inspection; this command only binds them to a child process.
package main
