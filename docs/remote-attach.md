# Remote attach: a cloud VM on the home fabric

Sandman is LAN-first: mDNS discovery, zero config, shell is the
scheduler. This recipe attaches **one remote host** (a cloud VM, a
laptop on hotel Wi-Fi, an agent sandbox) to the home daemon without
changing any of that. The transport is a thin private overlay —
[ZeroTier](https://www.zerotier.com/) or
[NetBird](https://netbird.io/) — and sandman adds exactly two things
on top of what already existed (`attach`, `-bind`, worker
`-control`/`-advertise`):

1. `SANDMAN_PEER_TOKEN` — an optional shared token gating the text
   protocol (`HELLO`/`NODES`/`STATS`/`RUN`), which HTTP Basic Auth
   never covered. `RUN` is code execution; on a trusted LAN that is
   the design, on an overlay shared beyond the LAN it needs a gate.
2. Static peers win: gossip and mDNS refresh a static peer's
   metadata but never overwrite the address `attach` pinned, so the
   LAN address the home fleet knows a node by cannot poison a remote
   client's view.

No certificates, no PKI, no new daemon. Overlay membership is
authorized once, by hand, in the overlay's own console; after that
nothing interactive stands between the remote host and the fabric
(no per-session re-auth checks — that failure mode is what this
recipe exists to avoid).

## Threat model, plainly

- The overlay is the perimeter. Anyone on it can *reach* port 4242;
  the peer token decides who can *speak* to it. Basic Auth gates the
  HTTP surface (API/MCP/dashboard), the worker token gates worker
  join and `/exec`, the peer token gates the text protocol. Set all
  three when the port is reachable beyond the LAN.
- Tokens cross cleartext TCP inside the overlay (the overlay itself
  is encrypted; a member who can sniff another member's traffic is
  out of scope). A token is a shared bearer secret, not identity:
  any holder can `RUN`. Rotate by changing the value everywhere.
- LAN behaviour is unchanged: with `SANDMAN_PEER_TOKEN` unset, the
  handshake is byte-identical to before, and mDNS discovery needs
  no token, no attach, no flags.
- Do not port-forward 4242 to the internet and call the token the
  firewall. It is a second factor behind a private network.

## Recipe: remote client → home daemon

1. **Overlay.** Create a ZeroTier network (or NetBird network),
   join the home daemon host and the remote VM, authorize both
   devices once in the console. Note the daemon host's overlay IP
   (e.g. `100.64.0.5` below — yours will differ).

2. **Home daemon.** Bind to the overlay address (or keep all
   interfaces and firewall 4242 to LAN + overlay), and set the
   three secrets in its environment:

   ```sh
   # /etc/sandman/auth.env, mode 0600
   SANDMAN_AUTH_USER=ops
   SANDMAN_AUTH_PASSWORD=<long-random>
   SANDMAN_WORKER_TOKEN=<long-random>
   SANDMAN_PEER_TOKEN=<long-random, no whitespace>
   ```

   ```sh
   sandman daemon -bind 100.64.0.5   # overlay only; LAN clients then
                                     # also dial the overlay address
   # or: sandman daemon              # all interfaces + firewall rules
   ```

   `-bind` takes one address. If LAN nodes must keep reaching the
   daemon at its LAN IP *and* the VM at its overlay IP, bind all
   interfaces and restrict 4242 with the host firewall instead.

3. **Remote VM.** Same peer token (and Basic Auth credentials for
   HTTP verbs) in the environment, then attach once:

   ```sh
   export SANDMAN_PEER_TOKEN=<same value>
   export SANDMAN_AUTH_USER=ops SANDMAN_AUTH_PASSWORD=<same value>
   sandman attach home 100.64.0.5:4242
   sandman nodes          # home, source=static, overlay address
   sandman run home -- alpine echo hello-from-home
   ```

   `attach` writes the peers file; the pinned address survives
   gossip, mDNS goodbyes, and restarts. `sandman detach home`
   forgets it.

## Recipe: remote worker → home daemon

A remote execution host joins the same overlay and points at the
daemon's overlay address; it advertises its own overlay address so
the daemon dials back over the overlay:

```sh
export SANDMAN_WORKER_TOKEN=<same value>
export SANDMAN_PEER_TOKEN=<same value>
sandman worker -name cloud-1 -port 4343 \
  -control http://100.64.0.5:4242 \
  -advertise 100.64.0.9:4343
```

The peer token on the worker gates its `STATS`/`NODES` replies the
same way; the worker token gates registration and `/exec` as
before. Placement, labels, and GPU flags are unchanged.

## Rollout order

Default-off makes the binary upgrade safe alone. To turn the peer
token on: upgrade daemon, workers, and clients first (a new client
talks to an old daemon fine — old servers ignore the token field),
then set `SANDMAN_PEER_TOKEN` everywhere and restart. A daemon with
the token set refuses tokenless clients with `ERR unauthorized`;
there is no mixed steady state, same as the worker token.
