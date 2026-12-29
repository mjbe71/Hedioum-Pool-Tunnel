# Reverse tunnel

Reverse mode lets the foreign daemon establish the physical connections to the
Iran hub. The hub still opens the logical streams and exposes the node's SOCKS,
TUN and gateway interfaces. You need an existing forward node config on the hub
and a foreign daemon config.

1. On the hub, set `umask 077`, then run
   `hedioum-tunnel reverse-iran --alias NAME --listen HUB_IP:8443 --allow FOREIGN_IP/32 --advertise HUB_ADDRESS:8443 > reverse-pairing.json`.
   Replace the addresses with your own. For an IPv6 source, use a `/128` CIDR.
   Redirect stdout into a file that only you can read. The pairing document
   contains a credential, so transfer it to the foreign host over a private channel.
2. On the hub, permit the listener's TCP port in your firewall for the foreign
   source CIDR if required. The command does not modify firewall rules. Restart
   the hub daemon.
3. On the foreign, run `hedioum-tunnel reverse-foreign < reverse-pairing.json`
   and restart the daemon. It uses a distinct reverse credential and keeps its
   regular listeners by default. Add `--dial-out-only` to skip those listeners
   and the foreign HTTP decoy.
4. Test a TCP download and a UDP request through the hub node's existing SOCKS
   address. With the reverse pipe count at its target, restart the foreign once
   and check that both recover. The first two
   pipes serve UDP, and the default third pipe serves TCP. Use `--pipes` when
   generating the pairing document to provision additional fixed pipes within
   the hub node's configured TCP maximum plus its two UDP pipes.

A pool-full rejection backs off before redial. When an admitted pipe retires,
the foreign replaces it while existing logical streams on that pipe drain.
The listener requires an explicit bind IP and source CIDR and uses the existing
TLS authentication and pre-auth connection limits.

To switch back, run `reverse-foreign --off` on the foreign and
`reverse-iran --alias NAME --off` on the hub. Restart both daemons and remove
the source-scoped firewall rule if you added one. The original forward settings
are retained in both configs.

When replacing a pre-v0.14 binary, run the update command from the new
executable, for example `sudo ./hedioum-tunnel-new update --file ./hedioum-tunnel-new`.
This installs the matching systemd unit before restarting the service. A reverse
pairing credential permits traffic through the foreign and does not authorize
server administration.

## Hub behind an existing TCP front proxy

Use `--listen 127.0.0.1:18443 --proxy-protocol --advertise HUB_ADDRESS:443`
with `reverse-iran`. Configure the local proxy to forward the public TCP
connection to that backend and send a PROXY protocol header. The listener
requires loopback when PROXY protocol is enabled and applies `--allow` to
the client IP carried by the proxy. Preserve the original TLS stream through
the proxy. The advertised port is what the foreign dials.

On a hub with multiple foreign nodes, each node normally uses a dedicated
reverse listener. To deliberately share one listener, run
`hedioum-tunnel reverse-shared-auth --on`, then configure the additional node with
`reverse-iran --alias SECOND --share-with FIRST --allow SECOND_CIDR --advertise HUB_ADDRESS:PORT`.
The shared socket inherits the first node's PROXY protocol setting. Each
foreign has a separate token and source CIDR, both checked for its own pool.
To turn shared auth off, move the nodes to separate addresses or disable
their reverse listeners before running `reverse-shared-auth --off`.

## Multiple hubs and optional scaling

On a foreign, `reverse-foreign --hub NAME < pairing.json` configures an
independent hub. A hub previously configured without `--hub` remains the default.
Use `reverse-foreign --hub NAME --off` to remove only that hub. The optional
`--dial-out-only` setting disables the foreign's inbound listeners if any
configured reverse hub requests it.

The default pipe count is fixed. To enable scaling, generate the pairing file
with `reverse-iran --pipes 3 --max-pipes 8` as part of the listener setup and
import it on the corresponding foreign. The maximum includes the two UDP pipes
and should fit the hub's TCP maximum plus those two pipes. The foreign expands
under sustained stream load. After an idle period it lowers its target and
lets existing pipes retire naturally. The change never closes a live pipe to
reach the lower target.

The terminal dashboard has a **Reverse tunnel** entry under **Advanced settings**
on both roles. On the hub, the node picker marks reverse nodes and editing a
reverse node opens its reverse listener settings. On the foreign, import the
pairing JSON through the masked prompt and select the hub by name. Restart the
daemon from the dashboard after saving.

## Speed testing and pipe replacement

On the hub, use `hedioum-tunnel speedtest --node NAME` or the speedtest entry in
the terminal dashboard. The reverse speedtest runs through the daemon's current
TCP pool and measures throughput with the configured pipe limits. It uses the
private local state socket and does not send traffic to a public test service.
The default pairing gives the foreign a fixed pipe count.

To check replacement without waiting for the lifecycle timer, run
`hedioum-tunnel reverse-retire --node NAME` on the hub. It marks one TCP pipe
as draining. The normal retirement signal asks the foreign to open a replacement,
while streams on the old pipe can finish. Watch for the requested retirement and
the next admitted pipe in the hub journal.
