// Package buildproxy is the host-side egress path for image-build RUN steps.
//
// Apple container guests normally reach the internet through vmnet's kernel
// NAT, which binds to the host's primary interface. A VPN that moves the
// default route without becoming the primary service (observed with Mullvad,
// NordVPN, and Tailscale exit nodes; apple/container#1881) leaves that NAT
// rule unmatched, so guest DNS and direct-IP traffic die while host processes
// keep working. A build that egresses through this proxy depends only on
// guest-to-host reachability, which is the same dependency ward's runtime
// provider proxy already has.
//
// The proxy is a guest-reachable host service, so it carries its own binding
// policy (docs/plan.md §5.4). It lives only for one build. It admits only
// connections addressed to the build network's gateway from that network's
// subnet, so ward's per-run writer networks and LAN peers cannot use it. It
// refuses loopback destinations, which a host-side forwarder would newly
// expose (a guest's own loopback never reached the host), along with
// private, shared-address (tailnet), and link-local destinations, which a
// build never needs.
//
// Facts about Apple container the proxy relies on: it attaches its BuildKit
// VM to the runtime network named "default", in NAT mode, while ward's
// credential-bearing writer networks are host-only. The guest-visible
// gateway address is not reliably bindable on the host
// (apple/container#856), so the proxy binds every interface and admits by
// address instead.
package buildproxy
