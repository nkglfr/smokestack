# Configuring targets, and adjusting them

A target that is badly sized produces noise: loss that is not loss, a median
that mixes machines, red bars that mean nothing. This page explains how to
size a target, how to recognise the three usual kinds of noise, and what to
change.

---

## The four settings

| Setting | What it does | Sensible values |
|---|---|---|
| **Interval** | Time between two passes, free from 10 s to a day | 60 s for most things, 30 s for a link you watch closely, 1800 s for a distant or fragile target |
| **Packets** | How many probes per pass | 10 is a good default; 20 gives finer percentiles but hits rate limiters harder |
| **Spacing** | Delay between two packets of a pass | 200 to 300 ms. Below 100 ms you are testing the target's rate limiter |
| **Timeout** | How long a reply is still counted | 1000 ms on a national path, 2000 ms intercontinental |
| **Keep measurements for** | Retention of this target, in days | 0 to follow the instance tiers; 7 or 30 for a test target |

A burst must fit in its interval, with margin: it must stay under 75 % of the
interval, and what it costs depends on the protocol. ICMP and DNS send their
packets without waiting for each other, so their burst is
`packets × spacing + timeout`. TCP, UDP echo, NTP, HTTP and SSH wait for each
answer, so theirs is `(packets − 1) × max(spacing, timeout) + timeout`: with a
3 s timeout, 10 packets spaced by 200 ms take 30 s rather than 5 s. smokestack
refuses a target that does not respect it; one saved before this was enforced
keeps running, and the advice panel suggests an interval that fits.

**The default worth knowing**: 10 packets spaced by 200 ms, every 60 s. It is
gentle on the target, gives 600 measurements an hour, and is what the
ready-made targets use.

### What the number of packets changes

Loss is a ratio, so the number of packets sets its resolution:

| Packets per pass | One lost packet reads as |
|---|---|
| 5 | 20 % loss on that pass |
| 10 | 10 % |
| 20 | 5 % |
| 50 | 2 % |

With 20 packets, a single lost packet draws a visible red bar, while the
15-minute figure may stay at 0.7 %. **The bar is not the story, the average
is.** If a target loses one packet here and there and you find the bars
distracting, lower the packet count rather than distrust the tool.

---

## The three kinds of noise, and what to do

### 1. The target rate-limits ICMP

**What you see.** A small, steady loss — a fraction of a percent to a few
percent — while `ping` from the same machine shows nothing. Very common
towards home routers, ONT, CPE, and towards public "proof" or test hosts.

**How to confirm**, from the server running the probe:

```sh
ping -c 100 -i 0.2 <target>     # the pattern smokestack uses: a burst
ping -c 100 -i 1   <target>     # one packet per second
```

Loss on the first and none on the second: the destination is limiting its
replies. Nothing is wrong with your network.

**What to change.** 10 packets spaced by 300 ms. The median and the
percentiles stay just as good; only the sensitivity to the limiter drops.

### 2. The name points at several machines

**What you see.** Loss in round fractions — 33 %, 50 %, 66 % — with an
interval that divides the 15-minute window. With a 5-minute interval, that
window holds three passes: one silent server out of three reads as 33 %.

**Why.** Names like `pool.ntp.org`, `fr.pool.ntp.org` or
`outlook.office365.com` resolve to a different machine every few minutes.
Each pass measures whichever server DNS returned, in a different place and
under a different load, and the ones ignoring ICMP look like packet loss.

**smokestack tells you.** A target whose name answered from several addresses
carries a notice in the back-office, listing the addresses seen in the last
24 hours. Its public page explains the situation to visitors too, but gives
only how many addresses answered — not which ones.

**What to change.** Press **Pin** to freeze the address actually measured, or
better, target a specific machine. For time servers, prefer a named
university server over a pool: the ready-made targets offer several.

### 3. The path really loses packets

**What you see.** Loss that both `ping` patterns reproduce, or that appears
at a given time of day, or on one address family only.

**That one is worth keeping.** This is what the tool is for. A traceroute is
taken automatically, compared with the last healthy path, and the hop that
changed or went silent is highlighted.

---

## Reading a target that fails completely

The back-office shows the reason under the target's name:

| Message | Meaning |
|---|---|
| `cannot resolve …` | The name has no address in the requested family. A target forced to IPv6 whose name has only an A record fails here |
| `IPv6 is not available on this probe` | The host has no IPv6, or the probe could not open an ICMPv6 socket |
| `no reply to N ICMP echo requests sent to …` | The packets left, nothing came back. The message gives the address actually probed |
| `the host answered: nothing is listening on UDP/…` | A UDP echo or DNS target whose host is up but runs nothing on that port |
| `no answer to N queries for …` | A DNS target: the queries left and nothing came back in time — which a resolver that still answers ping can very well do |
| `the resolver answered SERVFAIL to …` | Reachable, and failing to resolve: its upstream, its cache or its workers |
| `the server answered REFUSED to …` | The server will not answer this probe: an access list leaves out the probe's address, or an authoritative server was asked to recurse. A configuration to fix, not a path |

---

## Suggested settings by kind of target

| Target | Interval | Packets | Spacing | Timeout |
|---|---|---|---|---|
| Your transit providers, your exchanges | 60 s | 10 | 200 ms | 1000 ms |
| A link you are actively troubleshooting | 30 s | 10 | 200 ms | 1000 ms |
| Public resolvers, anycast services | 60 s | 10 | 200 ms | 1000 ms |
| A home router, an ONT, a CPE | 300 s | 10 | 300 ms | 1500 ms |
| An intercontinental destination | 60 s | 10 | 300 ms | 2000 ms |
| A TCP service (HTTPS, SSH, BGP) | 60 s | 5 | 500 ms | 2000 ms |
| A DNS resolver, timed on queries | 60 s | 10 | 200 ms | 2000 ms |

TCP targets open a real connection each time: keep the packet count low, and
prefer a service you are allowed to knock on.

**A TCP target reads no HTTP status code.** It opens a connection and times
the handshake. A service answering `403`, `401` or `500` is up and is
measured normally; only a refused connection, a timeout or a name that does
not resolve counts as a failure. If such a target fails while `curl` works
from the same host, look at the reason shown under its name — a missing port
is the usual cause.

---

## Measuring a DNS resolver

A resolver can answer ping perfectly while failing every query: the kernel
replies to ICMP, and the resolver behind it waits on an upstream that is gone
or a cache that is wedged. Choose **DNS query** as the protocol to time what
users actually wait for.

Each packet of the burst is one query over UDP, recursion desired, to the
target's host on port 53 (settable). The question is `. NS` unless you set
another, and that default is deliberate:

- every recursive resolver keeps the root NS set in its cache, because it
  cannot resolve anything without it, so the figure is the resolver's own
  answering time rather than the time it spends asking somebody else;
- on the rare miss, the question goes to the root servers, which exist to
  answer it — nobody else's name is looked up thousands of times a day.

To measure an authoritative server, or a name your users depend on, set a
name in the zone it serves and a type among `A`, `AAAA`, `NS`, `SOA`, `MX`
and `TXT`. An authoritative server asked for `.` usually answers `REFUSED`.

A forwarder is not a recursive resolver, and some do not cache every type:
dnsmasq, common on home routers and CPE, caches address records by default
and passes most other questions upstream, so `. NS` there times the upstream
as well. For such a box, ask for the `A` record of a name it answers often.

| The server answers | Counted as |
|---|---|
| `NOERROR` or `NXDOMAIN` | an answer, timed: the resolver did its job |
| an answer flagged truncated | an answer too: the resolver is what is timed, there is no retry over TCP |
| `SERVFAIL` | loss: the resolver is up and failing |
| `REFUSED` | loss, with a reason saying it is a configuration to fix |
| nothing within the timeout | loss |

The queries of a burst go out at the target's spacing without waiting for
answers, as ICMP echoes do. A resolver that says nothing therefore holds a
pass for the burst plus the timeout, never longer, and each query has the
same timeout wherever it sits in the burst: an answer that takes longer is
lost.

An answer counts only when it comes from the address and port queried and
repeats the random ID and the question of a query still waiting for it, so
it is never timed against another query. The one exception is a bare error
header carrying the right ID and no question, which is how Unbound refuses a
client its access control leaves out: it counts as the error it names, never
as an answer. Unbound refuses every client but localhost until told
otherwise, so on Unbound a `REFUSED` reason usually means no `access-control`
line allows the probe's address.

A DNS target is measured over an ordinary UDP socket. It has no response-time
breakdown, which is TCP-only, and a peer cannot be asked to double-check it.

**Upgrade remote probes before giving them a DNS target.** The embedded probe
and a separate probe on the same machine follow the service's version by
themselves, but a remote probe runs whatever was installed on its own
machine, and the service cannot tell which version that is. A remote probe
older than the release that introduced DNS targets cannot measure one:

| The remote probe runs | What it does with a DNS target |
|---|---|
| a 0.7 release | pings the resolver with ICMP, and the graph is labelled DNS |
| a 0.8 release | reports `unknown protocol "dns"` and measures nothing |

---

## Watching for topology changes

A transit provider decommissioning a peering degrades nothing measurable:
latency moves by a millisecond or two, and the path is no longer the same.
smokestack records a healthy path once a day, compares it with the previous
one, and notes a change of **AS path** as an event — visible on the graph, in
the log, and used as context if a degradation follows. Nobody is alerted for
it on its own.

**What the mark on a graph means.** It is the forward path, from your probe
to that one target, and nothing else: the traceroute now crosses different
networks than before. It says nothing about the return path — routing is
asymmetric and the way back is invisible from your side — and nothing about
your other targets, each of which has its own path. A graph without a mark
means no change was observed on that path, which is not the same as proof
that it never moved.

Two settings matter:

- **Reference traceroute every**, per target: leave it at the instance
  default (24 h) for most things, set 4 h on the paths you watch closely.
- The comparison is on AS paths, not addresses: an operator balancing traffic
  across parallel links raises nothing.
- A name answering from several machines raises nothing either: two reference traceroutes towards a pool did not go to the same server, so a different path there means a different destination, not a different route. Pin the address if you want one machine measured and one path drawn.

The mark belongs to its target alone. A route change towards one destination is never drawn on another target's graph, and the event names both ends of the path — this instance's AS, the AS announcing the address measured, and that address.

## Anycast destinations

An anycast address is one address served from many places, and which instance answers is a routing decision remade continuously by networks you do not control. The median then steps — 8 ms becoming 34 ms because the nearest instance withdrew — without anything being wrong.

Pinning does not help: the address was never the ambiguity, since the same address is a different machine depending on where the packets end up. On such a target, route changes are frequent and are the reading rather than the alarm; a latency step that coincides with one is almost always an instance change, while a step without one is worth looking at. Raise the thresholds or turn alerting off, and read the percentile bands rather than the median alone — two plateaux in one graph is normal here.

To follow one specific instance rather than the service, target its unicast address when the operator publishes one.

## Let the instance tell you

Rather than reading graphs, press **Why this loss?** next to a target. It
looks at the shape of the loss over the last 24 hours and names the cause:
one or two packets per burst and never a whole one is a limiter; whole passes
lost is a real outage; several packets at once, spread out, is the path. For
the first case it offers the gentler burst, in one click. For the second it
says plainly that changing the settings would only hide the problem.

## Should this be automatic?

smokestack deliberately does not retune a target on its own. Changing the
packet count changes the resolution of the loss figure, and changing the
interval changes the shape of the history: a graph that silently retunes
itself is no longer comparable with its own past, which is precisely what a
one-year history is for.

What it does instead is name what it sees — rate limiting, a rotating name, a
path that really loses — and offer the one-click change, so the decision stays
yours and is recorded.

---

## Being warned when it matters

*My targets alerting* in the back-office sends an alert when one of your
targets stays in incident for longer than you choose (5 minutes by default).
A traceroute is taken the moment the incident opens, and its path, compared
with the last healthy one, travels in the message. There is a silence window
per target so a flapping link does not wake anybody every hour, and an
optional notice when it recovers.

Alerts leave through the channels of *Notification channels*: email with your
own SMTP settings or the local sendmail, a webhook, Slack, Teams, Telegram,
Twilio (SMS and WhatsApp), OVHcloud SMS, GatewayAPI. Chat and SMS get a
shortened message; email carries the traceroute. Test each channel with the
button next to it.

Alerting has two switches: the global one on that screen, and one per target
(*Alerts* in the target list). A target left out is still measured and its
incidents still recorded — you simply are not woken up for it. Useful for a
target known to be noisy, a test target, or a destination whose owner you do
not control.

---

## Proving a problem to another network

The measurement is only half the job. The other half is convincing the
network on the other side, which does not see what you see.

Press **Share** next to a target: you get a read-only link to that one
target, valid for as long as you choose, revocable at any time. Put it in
the ticket you open with your transit provider, or in the mail to another
AS's NOC.

What they get, without an account and without seeing anything else you
monitor:

- the percentile bands over up to a year, so an evening congestion or a
  slow drift is obvious rather than asserted;
- the loss, on that path only;
- the traceroutes taken **at the moment** the path left its baseline,
  compared with the last healthy path, with the hop that changed marked;
- who measured and from where, stated on the page, so the numbers mean
  something to someone who has never heard of your instance.

That is usually enough to move a ticket from "we see nothing on our side" to
a discussion about a specific link. And it keeps working after the fix: the
history shows whether the problem actually went away.

**From the traceroute to the NOC.** In the back-office, a hop belonging to
another AS carries a **NOC** button: it reads what that network declares in
PeeringDB — NOC contact, phone, peering policy, looking glass — and writes
the mail, with both AS numbers, the destination, the time and the hop. One
click attaches a share link to it. The point is to remove the two things that
waste an evening: finding who to write to, and explaining the context.

**Two habits worth having.** Put the ticket number or the AS in the link's
note, so you know months later who holds which link. And give the link an
expiry — 30 days covers an incident; a link without one outlives the reason
it was created.

---

## Showing a target's status on your own pages

Press **Badge** next to a target shown on the public pages (public, enabled,
in a public category): you get a small image of its status — nominal,
degraded, incident, maintenance — for your website, a README or your
PeeringDB notes, with the Markdown and the HTML ready to paste. It can show
the availability over a period or the current median instead, and `?label=`
changes the text on the left. The figures read exactly as on the target's
page; a period the target has not been measured across shows *since <date>*
rather than the period's name.

The snippets use the instance's public address, set under **Publisher page →
Address of this instance** (or `federation.base_url`). Without one they fall
back to the address you are browsing from, and the panel says so: check it is
one your readers can reach.

A badge is public by construction. A private target has none, and a share
link does not unlock one: whatever sits in an image address is published to
everyone who reads the page, so a share link belongs in a ticket, never in an
`<img>`.
