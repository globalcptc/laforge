// netsetup: static network configuration for a native OCI container in the
// Incus builder's `vlan` network mode.
//
// In vlan mode the container's NIC is attached to a pre-existing host bridge
// with no Incus-managed DHCP, and an OCI image has no cloud-init to configure
// it. The agent is already the container's entrypoint (supervisor mode), so it
// configures the interface itself -- address, MTU, default route, resolv.conf --
// BEFORE the gateway loop or the supervised app start. The builder passes the
// config as LAFORGE_NET_* env vars, and only in vlan mode: with no
// LAFORGE_NET_ADDRESS this module does nothing (beyond clearing a stale
// success marker).
//
// Implementation is raw rtnetlink over a NETLINK_ROUTE socket (libc only): OCI
// images often lack the `ip` binary, so shelling out isn't an option, and a full
// rtnetlink crate would drag in an async runtime. The message builders are pure
// byte-layout code (compiled and unit-tested on every platform); only the socket
// I/O is Linux-only.
//
// Success: an empty marker file is written at /run/laforge-net-ok, which the Go
// builder polls for via the Incus files API to confirm setup early. Any stale
// marker is removed at the very start so a failed restart can't look
// successful.
//
// Failure is FATAL by design: a container whose network isn't configured must
// not start its app (it would come up unreachable and confuse whoever is
// debugging it). After ~30s of retries the agent writes exactly one line to
// stderr -- `laforge-agent: network setup failed: <step>: <error>` -- and exits
// 78 (EX_CONFIG). That stderr line is a deliberate exception to the agent's
// silent-by-default logging: the Go builder watches for the container stopping
// and reads it from the console log to report a real error.

#![cfg_attr(not(target_os = "linux"), allow(dead_code))]

use std::fmt;
use std::net::Ipv4Addr;

/// Exit code for a fatal network-setup failure (sysexits EX_CONFIG).
pub const EXIT_CODE: i32 = 78;

/// Empty file written once setup succeeds; the builder polls for it.
pub const SUCCESS_MARKER: &str = "/run/laforge-net-ok";

#[cfg(target_os = "linux")]
const RETRY_TOTAL: std::time::Duration = std::time::Duration::from_secs(30);
#[cfg(target_os = "linux")]
const RETRY_INTERVAL: std::time::Duration = std::time::Duration::from_secs(2);

/// Parsed LAFORGE_NET_* configuration.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NetConfig {
    pub iface: String,
    pub addr: Ipv4Addr,
    pub prefix: u8,
    pub gateway: Option<Ipv4Addr>,
    pub dns: Vec<Ipv4Addr>,
    pub mtu: Option<u32>,
}

/// A failed setup step: `step` names what was being done, `msg` the cause.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NetError {
    pub step: &'static str,
    pub msg: String,
}

impl NetError {
    fn new(step: &'static str, msg: impl Into<String>) -> Self {
        NetError { step, msg: msg.into() }
    }
}

impl fmt::Display for NetError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}: {}", self.step, self.msg)
    }
}

/// The one stderr line written on fatal failure.
pub fn fatal_line(err: &NetError) -> String {
    format!("laforge-agent: network setup failed: {err}")
}

/// parse_config reads the LAFORGE_NET_* values through `get` (pure, so tests
/// don't touch the process env). Ok(None) = not configured (no address): do
/// nothing. Err = present but malformed, which is fatal.
pub fn parse_config<F>(get: F) -> Result<Option<NetConfig>, NetError>
where
    F: Fn(&str) -> Option<String>,
{
    let val = |k: &str| get(k).map(|s| s.trim().to_string()).filter(|s| !s.is_empty());

    let Some(address) = val("LAFORGE_NET_ADDRESS") else {
        return Ok(None);
    };
    let (ip_s, prefix_s) = address
        .split_once('/')
        .ok_or_else(|| NetError::new("config", format!("LAFORGE_NET_ADDRESS {address:?} is not CIDR (want a.b.c.d/nn)")))?;
    let addr: Ipv4Addr = ip_s
        .trim()
        .parse()
        .map_err(|_| NetError::new("config", format!("LAFORGE_NET_ADDRESS {address:?}: bad IPv4 address")))?;
    let prefix: u8 = prefix_s
        .trim()
        .parse()
        .map_err(|_| NetError::new("config", format!("LAFORGE_NET_ADDRESS {address:?}: bad prefix length")))?;
    if prefix > 32 {
        return Err(NetError::new("config", format!("LAFORGE_NET_ADDRESS {address:?}: prefix length {prefix} > 32")));
    }

    let iface = val("LAFORGE_NET_IFACE").unwrap_or_else(|| "eth0".to_string());
    // IFNAMSIZ is 16 including the NUL.
    if iface.len() > 15 || iface.contains('/') || iface.chars().any(|c| c.is_whitespace() || c == '\0') {
        return Err(NetError::new("config", format!("LAFORGE_NET_IFACE {iface:?}: invalid interface name")));
    }

    let gateway = match val("LAFORGE_NET_GATEWAY") {
        None => None,
        Some(g) => Some(
            g.parse::<Ipv4Addr>()
                .map_err(|_| NetError::new("config", format!("LAFORGE_NET_GATEWAY {g:?}: bad IPv4 address")))?,
        ),
    };

    let mut dns = Vec::new();
    if let Some(list) = val("LAFORGE_NET_DNS") {
        for part in list.split(',').map(str::trim).filter(|s| !s.is_empty()) {
            dns.push(
                part.parse::<Ipv4Addr>()
                    .map_err(|_| NetError::new("config", format!("LAFORGE_NET_DNS entry {part:?}: bad IPv4 address")))?,
            );
        }
    }

    let mtu = match val("LAFORGE_NET_MTU") {
        None => None,
        Some(m) => {
            let n: u32 = m
                .parse()
                .map_err(|_| NetError::new("config", format!("LAFORGE_NET_MTU {m:?}: not an integer")))?;
            if !(68..=65535).contains(&n) {
                return Err(NetError::new("config", format!("LAFORGE_NET_MTU {n}: out of range 68-65535")));
            }
            Some(n)
        }
    };

    Ok(Some(NetConfig { iface, addr, prefix, gateway, dns, mtu }))
}

/// resolv_conf renders /etc/resolv.conf contents for the DNS list.
pub fn resolv_conf(dns: &[Ipv4Addr]) -> String {
    let mut s = String::from("# written by laforge-agent (vlan network mode)\n");
    for d in dns {
        s.push_str(&format!("nameserver {d}\n"));
    }
    s
}

// ---------------------------------------------------------------------------
// rtnetlink message building (pure; Linux ABI constants defined here so this
// compiles and tests on every platform).
// ---------------------------------------------------------------------------

const AF_INET: u8 = 2;

const NLMSG_HDRLEN: usize = 16;
const NLMSG_ERROR: u16 = 2;
const NLMSG_DONE: u16 = 3;

const NLM_F_REQUEST: u16 = 0x1;
const NLM_F_MULTI: u16 = 0x2;
const NLM_F_ACK: u16 = 0x4;
const NLM_F_DUMP: u16 = 0x300;
const NLM_F_REPLACE: u16 = 0x100;
const NLM_F_CREATE: u16 = 0x400;

const RTM_NEWLINK: u16 = 16;
const RTM_NEWADDR: u16 = 20;
const RTM_DELADDR: u16 = 21;
const RTM_GETADDR: u16 = 22;
const RTM_NEWROUTE: u16 = 24;

const IFF_UP: u32 = 0x1;
const IFLA_MTU: u16 = 4;

const IFA_ADDRESS: u16 = 1;
const IFA_LOCAL: u16 = 2;
const IFA_BROADCAST: u16 = 4;

const RTA_OIF: u16 = 4;
const RTA_GATEWAY: u16 = 5;
const RT_TABLE_MAIN: u8 = 254;
const RTPROT_STATIC: u8 = 4;
const RT_SCOPE_UNIVERSE: u8 = 0;
const RTN_UNICAST: u8 = 1;

fn align4(n: usize) -> usize {
    (n + 3) & !3
}

/// Netlink message under construction: header + fixed body + rtattrs.
struct Msg {
    buf: Vec<u8>,
}

impl Msg {
    fn new(ty: u16, flags: u16, seq: u32) -> Self {
        let mut buf = Vec::with_capacity(64);
        buf.extend_from_slice(&0u32.to_ne_bytes()); // nlmsg_len, patched in finish
        buf.extend_from_slice(&ty.to_ne_bytes());
        buf.extend_from_slice(&flags.to_ne_bytes());
        buf.extend_from_slice(&seq.to_ne_bytes());
        buf.extend_from_slice(&0u32.to_ne_bytes()); // nlmsg_pid: kernel assigns
        Msg { buf }
    }

    fn body(mut self, bytes: &[u8]) -> Self {
        self.buf.extend_from_slice(bytes);
        self.pad();
        self
    }

    fn attr(mut self, ty: u16, data: &[u8]) -> Self {
        let len = (4 + data.len()) as u16;
        self.buf.extend_from_slice(&len.to_ne_bytes());
        self.buf.extend_from_slice(&ty.to_ne_bytes());
        self.buf.extend_from_slice(data);
        self.pad();
        self
    }

    fn pad(&mut self) {
        while self.buf.len() % 4 != 0 {
            self.buf.push(0);
        }
    }

    fn finish(mut self) -> Vec<u8> {
        let len = self.buf.len() as u32;
        self.buf[0..4].copy_from_slice(&len.to_ne_bytes());
        self.buf
    }
}

// struct ifinfomsg { u8 family; u8 pad; u16 type; i32 index; u32 flags; u32 change; }
fn ifinfomsg(index: u32, flags: u32, change: u32) -> [u8; 16] {
    let mut b = [0u8; 16];
    b[0] = 0; // AF_UNSPEC
    b[4..8].copy_from_slice(&(index as i32).to_ne_bytes());
    b[8..12].copy_from_slice(&flags.to_ne_bytes());
    b[12..16].copy_from_slice(&change.to_ne_bytes());
    b
}

// struct ifaddrmsg { u8 family; u8 prefixlen; u8 flags; u8 scope; u32 index; }
fn ifaddrmsg(prefix: u8, index: u32) -> [u8; 8] {
    let mut b = [0u8; 8];
    b[0] = AF_INET;
    b[1] = prefix;
    b[3] = RT_SCOPE_UNIVERSE;
    b[4..8].copy_from_slice(&index.to_ne_bytes());
    b
}

/// RTM_NEWLINK setting IFF_UP (only that flag changes).
fn build_link_up(seq: u32, index: u32) -> Vec<u8> {
    Msg::new(RTM_NEWLINK, NLM_F_REQUEST | NLM_F_ACK, seq).body(&ifinfomsg(index, IFF_UP, IFF_UP)).finish()
}

/// RTM_NEWLINK setting IFLA_MTU (no flag change).
fn build_set_mtu(seq: u32, index: u32, mtu: u32) -> Vec<u8> {
    Msg::new(RTM_NEWLINK, NLM_F_REQUEST | NLM_F_ACK, seq)
        .body(&ifinfomsg(index, 0, 0))
        .attr(IFLA_MTU, &mtu.to_ne_bytes())
        .finish()
}

/// RTM_GETADDR dump of all IPv4 addresses.
fn build_get_addrs(seq: u32) -> Vec<u8> {
    Msg::new(RTM_GETADDR, NLM_F_REQUEST | NLM_F_DUMP, seq).body(&ifaddrmsg(0, 0)).finish()
}

/// RTM_DELADDR for one address on an interface.
fn build_del_addr(seq: u32, index: u32, addr: Ipv4Addr, prefix: u8) -> Vec<u8> {
    Msg::new(RTM_DELADDR, NLM_F_REQUEST | NLM_F_ACK, seq)
        .body(&ifaddrmsg(prefix, index))
        .attr(IFA_LOCAL, &addr.octets())
        .finish()
}

fn broadcast(addr: Ipv4Addr, prefix: u8) -> Option<Ipv4Addr> {
    if prefix >= 31 {
        return None;
    }
    let mask: u32 = if prefix == 0 { 0 } else { u32::MAX << (32 - prefix) };
    Some(Ipv4Addr::from(u32::from(addr) | !mask))
}

/// RTM_NEWADDR (create-or-replace) with IFA_LOCAL, IFA_ADDRESS and, for
/// prefixes < 31, IFA_BROADCAST.
fn build_new_addr(seq: u32, index: u32, addr: Ipv4Addr, prefix: u8) -> Vec<u8> {
    let mut m = Msg::new(RTM_NEWADDR, NLM_F_REQUEST | NLM_F_ACK | NLM_F_CREATE | NLM_F_REPLACE, seq)
        .body(&ifaddrmsg(prefix, index))
        .attr(IFA_LOCAL, &addr.octets())
        .attr(IFA_ADDRESS, &addr.octets());
    if let Some(b) = broadcast(addr, prefix) {
        m = m.attr(IFA_BROADCAST, &b.octets());
    }
    m.finish()
}

/// RTM_NEWROUTE (create-or-replace) for the IPv4 default route via `gw` out
/// interface `index` in the main table.
fn build_default_route(seq: u32, index: u32, gw: Ipv4Addr) -> Vec<u8> {
    // struct rtmsg { u8 family, dst_len, src_len, tos, table, protocol, scope, type; u32 flags; }
    let rtmsg = [AF_INET, 0, 0, 0, RT_TABLE_MAIN, RTPROT_STATIC, RT_SCOPE_UNIVERSE, RTN_UNICAST, 0, 0, 0, 0];
    Msg::new(RTM_NEWROUTE, NLM_F_REQUEST | NLM_F_ACK | NLM_F_CREATE | NLM_F_REPLACE, seq)
        .body(&rtmsg)
        .attr(RTA_GATEWAY, &gw.octets())
        .attr(RTA_OIF, &index.to_ne_bytes())
        .finish()
}

/// Split a receive buffer into (type, flags, seq, payload-after-header).
fn split_messages(mut buf: &[u8]) -> Vec<(u16, u16, u32, &[u8])> {
    let mut out = Vec::new();
    while buf.len() >= NLMSG_HDRLEN {
        let len = u32::from_ne_bytes(buf[0..4].try_into().unwrap()) as usize;
        if len < NLMSG_HDRLEN || len > buf.len() {
            break;
        }
        let ty = u16::from_ne_bytes(buf[4..6].try_into().unwrap());
        let flags = u16::from_ne_bytes(buf[6..8].try_into().unwrap());
        let seq = u32::from_ne_bytes(buf[8..12].try_into().unwrap());
        out.push((ty, flags, seq, &buf[NLMSG_HDRLEN..len]));
        let next = align4(len).min(buf.len());
        buf = &buf[next..];
    }
    out
}

/// Parse an RTM_NEWADDR dump entry into (ifindex, local address, prefix).
fn parse_addr_entry(payload: &[u8]) -> Option<(u32, Ipv4Addr, u8)> {
    if payload.len() < 8 || payload[0] != AF_INET {
        return None;
    }
    let prefix = payload[1];
    let index = u32::from_ne_bytes(payload[4..8].try_into().unwrap());
    let mut attrs = &payload[8..];
    let (mut local, mut address) = (None, None);
    while attrs.len() >= 4 {
        let alen = u16::from_ne_bytes(attrs[0..2].try_into().unwrap()) as usize;
        let aty = u16::from_ne_bytes(attrs[2..4].try_into().unwrap());
        if alen < 4 || alen > attrs.len() {
            break;
        }
        let data = &attrs[4..alen];
        if data.len() == 4 {
            let ip = Ipv4Addr::new(data[0], data[1], data[2], data[3]);
            match aty {
                IFA_LOCAL => local = Some(ip),
                IFA_ADDRESS => address = Some(ip),
                _ => {}
            }
        }
        attrs = &attrs[align4(alen).min(attrs.len())..];
    }
    local.or(address).map(|ip| (index, ip, prefix))
}

// ---------------------------------------------------------------------------
// Linux: the socket and the apply sequence.
// ---------------------------------------------------------------------------

#[cfg(target_os = "linux")]
mod sys {
    use super::*;
    use std::io;

    pub struct Netlink {
        fd: libc::c_int,
        seq: u32,
    }

    impl Drop for Netlink {
        fn drop(&mut self) {
            unsafe { libc::close(self.fd) };
        }
    }

    impl Netlink {
        pub fn open() -> io::Result<Self> {
            let fd = unsafe { libc::socket(libc::AF_NETLINK, libc::SOCK_RAW | libc::SOCK_CLOEXEC, libc::NETLINK_ROUTE) };
            if fd < 0 {
                return Err(io::Error::last_os_error());
            }
            let nl = Netlink { fd, seq: 1 };
            let mut sa: libc::sockaddr_nl = unsafe { std::mem::zeroed() };
            sa.nl_family = libc::AF_NETLINK as libc::sa_family_t;
            let rc = unsafe {
                libc::bind(
                    fd,
                    &sa as *const libc::sockaddr_nl as *const libc::sockaddr,
                    std::mem::size_of::<libc::sockaddr_nl>() as libc::socklen_t,
                )
            };
            if rc < 0 {
                return Err(io::Error::last_os_error());
            }
            // Never hang forever on a reply.
            let tv = libc::timeval { tv_sec: 5, tv_usec: 0 };
            unsafe {
                libc::setsockopt(
                    fd,
                    libc::SOL_SOCKET,
                    libc::SO_RCVTIMEO,
                    &tv as *const libc::timeval as *const libc::c_void,
                    std::mem::size_of::<libc::timeval>() as libc::socklen_t,
                )
            };
            Ok(nl)
        }

        pub fn next_seq(&mut self) -> u32 {
            self.seq = self.seq.wrapping_add(1);
            self.seq
        }

        fn send(&self, msg: &[u8]) -> io::Result<()> {
            let n = unsafe { libc::send(self.fd, msg.as_ptr() as *const libc::c_void, msg.len(), 0) };
            if n < 0 {
                return Err(io::Error::last_os_error());
            }
            Ok(())
        }

        fn recv(&self, buf: &mut [u8]) -> io::Result<usize> {
            let n = unsafe { libc::recv(self.fd, buf.as_mut_ptr() as *mut libc::c_void, buf.len(), 0) };
            if n < 0 {
                return Err(io::Error::last_os_error());
            }
            Ok(n as usize)
        }

        /// Send a request with NLM_F_ACK and wait for its NLMSG_ERROR ack.
        /// Returns the (positive) errno on a kernel error, 0 on success.
        pub fn request(&self, msg: &[u8], seq: u32) -> io::Result<i32> {
            self.send(msg)?;
            let mut buf = vec![0u8; 65536];
            loop {
                let n = self.recv(&mut buf)?;
                for (ty, _flags, mseq, payload) in split_messages(&buf[..n]) {
                    if mseq != seq {
                        continue;
                    }
                    if ty == NLMSG_ERROR && payload.len() >= 4 {
                        let err = i32::from_ne_bytes(payload[0..4].try_into().unwrap());
                        return Ok(-err);
                    }
                }
            }
        }

        /// Send a dump request and collect every RTM_NEWADDR entry.
        pub fn dump_addrs(&self, msg: &[u8], seq: u32) -> io::Result<Vec<(u32, Ipv4Addr, u8)>> {
            self.send(msg)?;
            let mut buf = vec![0u8; 65536];
            let mut out = Vec::new();
            loop {
                let n = self.recv(&mut buf)?;
                for (ty, flags, mseq, payload) in split_messages(&buf[..n]) {
                    if mseq != seq {
                        continue;
                    }
                    match ty {
                        NLMSG_DONE => return Ok(out),
                        NLMSG_ERROR if payload.len() >= 4 => {
                            let err = i32::from_ne_bytes(payload[0..4].try_into().unwrap());
                            if err != 0 {
                                return Err(io::Error::from_raw_os_error(-err));
                            }
                            return Ok(out);
                        }
                        RTM_NEWADDR => {
                            if let Some(e) = parse_addr_entry(payload) {
                                out.push(e);
                            }
                            if flags & NLM_F_MULTI == 0 {
                                return Ok(out);
                            }
                        }
                        _ => {}
                    }
                }
            }
        }
    }

    fn check(step: &'static str, r: io::Result<i32>) -> Result<(), NetError> {
        match r {
            Ok(0) => Ok(()),
            Ok(errno) => Err(NetError::new(step, io::Error::from_raw_os_error(errno).to_string())),
            Err(e) => Err(NetError::new(step, e.to_string())),
        }
    }

    pub fn ifindex(name: &str) -> Result<u32, NetError> {
        let c = std::ffi::CString::new(name).map_err(|_| NetError::new("link", "interface name contains NUL"))?;
        let idx = unsafe { libc::if_nametoindex(c.as_ptr()) };
        if idx == 0 {
            return Err(NetError::new("link", format!("interface {name} not found: {}", io::Error::last_os_error())));
        }
        Ok(idx)
    }

    /// apply runs the full idempotent sequence once.
    pub fn apply(cfg: &NetConfig) -> Result<(), NetError> {
        let index = ifindex(&cfg.iface)?;
        let mut nl = Netlink::open().map_err(|e| NetError::new("netlink", e.to_string()))?;

        if let Some(mtu) = cfg.mtu {
            let seq = nl.next_seq();
            check("mtu", nl.request(&build_set_mtu(seq, index, mtu), seq))?;
        }

        let seq = nl.next_seq();
        check("link", nl.request(&build_link_up(seq, index), seq))?;

        // Flush existing IPv4 addresses on the interface (a restart, or
        // anything the runtime pre-assigned), then add ours.
        let seq = nl.next_seq();
        let addrs = nl.dump_addrs(&build_get_addrs(seq), seq).map_err(|e| NetError::new("flush", e.to_string()))?;
        for (idx, ip, prefix) in addrs.into_iter().filter(|(i, _, _)| *i == index) {
            let seq = nl.next_seq();
            match nl.request(&build_del_addr(seq, idx, ip, prefix), seq) {
                // Already gone is fine.
                Ok(0) | Ok(libc::EADDRNOTAVAIL) | Ok(libc::ENOENT) | Ok(libc::ESRCH) => {}
                other => check("flush", other).map_err(|e| NetError::new("flush", format!("delete {ip}/{prefix}: {}", e.msg)))?,
            }
        }

        let seq = nl.next_seq();
        check("address", nl.request(&build_new_addr(seq, index, cfg.addr, cfg.prefix), seq))
            .map_err(|e| NetError::new("address", format!("add {}/{}: {}", cfg.addr, cfg.prefix, e.msg)))?;

        if let Some(gw) = cfg.gateway {
            let seq = nl.next_seq();
            check("route", nl.request(&build_default_route(seq, index, gw), seq))
                .map_err(|e| NetError::new("route", format!("default via {gw}: {}", e.msg)))?;
        }

        if !cfg.dns.is_empty() {
            std::fs::write("/etc/resolv.conf", resolv_conf(&cfg.dns))
                .map_err(|e| NetError::new("dns", format!("write /etc/resolv.conf: {e}")))?;
        }
        Ok(())
    }
}

/// configure_or_exit is called first thing in container supervisor mode. It
/// always clears a stale success marker. With no LAFORGE_NET_ADDRESS it then
/// returns. Otherwise it configures the interface (retrying ~30s) and writes
/// the success marker; on final failure -- or a malformed config -- it writes
/// the single fatal stderr line and exits EXIT_CODE without returning.
#[cfg(target_os = "linux")]
pub fn configure_or_exit() {
    // A previous run's marker must never make a failed restart look good.
    let _ = std::fs::remove_file(SUCCESS_MARKER);

    let cfg = match parse_config(|k| std::env::var(k).ok()) {
        Ok(None) => return,
        Ok(Some(c)) => c,
        Err(e) => fatal(&e),
    };
    crate::dlog!(
        "laforge-agent: netsetup: configuring {} {}/{} gw={:?} dns={:?} mtu={:?}",
        cfg.iface,
        cfg.addr,
        cfg.prefix,
        cfg.gateway,
        cfg.dns,
        cfg.mtu
    );
    let start = std::time::Instant::now();
    loop {
        match sys::apply(&cfg) {
            Ok(()) => {
                crate::dlog!("laforge-agent: netsetup: {} configured", cfg.iface);
                // Best-effort: the builder polls for this; a failure to write
                // it only costs the early confirmation, not the container.
                let _ = std::fs::create_dir_all("/run");
                if let Err(e) = std::fs::write(SUCCESS_MARKER, b"") {
                    crate::dlog!("laforge-agent: netsetup: could not write {SUCCESS_MARKER}: {e}");
                }
                return;
            }
            Err(e) => {
                if start.elapsed() + RETRY_INTERVAL > RETRY_TOTAL {
                    fatal(&e);
                }
                crate::dlog!("laforge-agent: netsetup: attempt failed ({e}); retrying");
                std::thread::sleep(RETRY_INTERVAL);
            }
        }
    }
}

#[cfg(target_os = "linux")]
fn fatal(e: &NetError) -> ! {
    use std::io::Write;
    let _ = writeln!(std::io::stderr(), "{}", fatal_line(e));
    std::process::exit(EXIT_CODE)
}

/// Non-Linux stub: vlan-mode static networking only applies to Linux OCI
/// containers, so this is a no-op (logged if the env asked for it).
#[cfg(not(target_os = "linux"))]
pub fn configure_or_exit() {
    if let Ok(Some(cfg)) = parse_config(|k| std::env::var(k).ok()) {
        crate::dlog!("laforge-agent: netsetup: ignoring LAFORGE_NET_* for {} on a non-Linux platform", cfg.iface);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::HashMap;

    fn env(pairs: &[(&str, &str)]) -> impl Fn(&str) -> Option<String> {
        let m: HashMap<String, String> = pairs.iter().map(|(k, v)| (k.to_string(), v.to_string())).collect();
        move |k| m.get(k).cloned()
    }

    fn u16_at(b: &[u8], i: usize) -> u16 {
        u16::from_ne_bytes(b[i..i + 2].try_into().unwrap())
    }
    fn u32_at(b: &[u8], i: usize) -> u32 {
        u32::from_ne_bytes(b[i..i + 4].try_into().unwrap())
    }

    /// Walk the rtattrs starting at `off`, returning (type, data).
    fn attrs(b: &[u8], mut off: usize) -> Vec<(u16, Vec<u8>)> {
        let mut out = Vec::new();
        while off + 4 <= b.len() {
            let len = u16_at(b, off) as usize;
            let ty = u16_at(b, off + 2);
            out.push((ty, b[off + 4..off + len].to_vec()));
            off += align4(len);
        }
        out
    }

    #[test]
    fn parse_missing_address_is_none() {
        assert_eq!(parse_config(env(&[])), Ok(None));
        assert_eq!(parse_config(env(&[("LAFORGE_NET_ADDRESS", "  "), ("LAFORGE_NET_GATEWAY", "10.0.0.1")])), Ok(None));
    }

    #[test]
    fn parse_full_and_defaults() {
        let c = parse_config(env(&[
            ("LAFORGE_NET_ADDRESS", "10.0.1.20/24"),
            ("LAFORGE_NET_GATEWAY", "10.0.1.1"),
            ("LAFORGE_NET_DNS", "10.200.0.53, 1.1.1.1,"),
            ("LAFORGE_NET_MTU", "1450"),
            ("LAFORGE_NET_IFACE", "eth1"),
        ]))
        .unwrap()
        .unwrap();
        assert_eq!(c.iface, "eth1");
        assert_eq!(c.addr, Ipv4Addr::new(10, 0, 1, 20));
        assert_eq!(c.prefix, 24);
        assert_eq!(c.gateway, Some(Ipv4Addr::new(10, 0, 1, 1)));
        assert_eq!(c.dns, vec![Ipv4Addr::new(10, 200, 0, 53), Ipv4Addr::new(1, 1, 1, 1)]);
        assert_eq!(c.mtu, Some(1450));

        let d = parse_config(env(&[("LAFORGE_NET_ADDRESS", "192.168.5.9/32")])).unwrap().unwrap();
        assert_eq!(d.iface, "eth0");
        assert_eq!(d.prefix, 32);
        assert_eq!(d.gateway, None);
        assert!(d.dns.is_empty());
        assert_eq!(d.mtu, None);
    }

    #[test]
    fn parse_malformed() {
        let bad = [
            vec![("LAFORGE_NET_ADDRESS", "10.0.1.20")],
            vec![("LAFORGE_NET_ADDRESS", "10.0.1.300/24")],
            vec![("LAFORGE_NET_ADDRESS", "10.0.1.20/33")],
            vec![("LAFORGE_NET_ADDRESS", "10.0.1.20/x")],
            vec![("LAFORGE_NET_ADDRESS", "10.0.1.20/24"), ("LAFORGE_NET_GATEWAY", "gw")],
            vec![("LAFORGE_NET_ADDRESS", "10.0.1.20/24"), ("LAFORGE_NET_DNS", "1.1.1.1,dns.example")],
            vec![("LAFORGE_NET_ADDRESS", "10.0.1.20/24"), ("LAFORGE_NET_MTU", "big")],
            vec![("LAFORGE_NET_ADDRESS", "10.0.1.20/24"), ("LAFORGE_NET_MTU", "10")],
            vec![("LAFORGE_NET_ADDRESS", "10.0.1.20/24"), ("LAFORGE_NET_IFACE", "averyveryverylongname")],
        ];
        for case in bad {
            let err = parse_config(env(&case)).expect_err(&format!("{case:?} should fail"));
            assert_eq!(err.step, "config");
        }
    }

    #[test]
    fn fatal_line_format() {
        let e = NetError::new("route", "default via 10.0.1.1: Network is unreachable");
        assert_eq!(fatal_line(&e), "laforge-agent: network setup failed: route: default via 10.0.1.1: Network is unreachable");
    }

    #[test]
    fn resolv_conf_lines() {
        let s = resolv_conf(&[Ipv4Addr::new(10, 200, 0, 53), Ipv4Addr::new(1, 1, 1, 1)]);
        assert!(s.ends_with("nameserver 10.200.0.53\nnameserver 1.1.1.1\n"));
    }

    #[test]
    fn link_up_layout() {
        let m = build_link_up(7, 3);
        assert_eq!(m.len(), 32);
        assert_eq!(u32_at(&m, 0), 32);
        assert_eq!(u16_at(&m, 4), RTM_NEWLINK);
        assert_eq!(u16_at(&m, 6), NLM_F_REQUEST | NLM_F_ACK);
        assert_eq!(u32_at(&m, 8), 7);
        assert_eq!(m[16], 0); // AF_UNSPEC
        assert_eq!(u32_at(&m, 20), 3); // ifi_index
        assert_eq!(u32_at(&m, 24), IFF_UP); // ifi_flags
        assert_eq!(u32_at(&m, 28), IFF_UP); // ifi_change
    }

    #[test]
    fn mtu_layout() {
        let m = build_set_mtu(2, 4, 1450);
        assert_eq!(u32_at(&m, 0) as usize, m.len());
        assert_eq!(m.len(), 16 + 16 + 8);
        assert_eq!(u32_at(&m, 24), 0); // no flag change
        assert_eq!(u32_at(&m, 28), 0);
        assert_eq!(attrs(&m, 32), vec![(IFLA_MTU, 1450u32.to_ne_bytes().to_vec())]);
    }

    #[test]
    fn new_addr_layout() {
        let m = build_new_addr(9, 5, Ipv4Addr::new(10, 0, 1, 20), 24);
        assert_eq!(u32_at(&m, 0) as usize, m.len());
        assert_eq!(m.len(), 16 + 8 + 3 * 8);
        assert_eq!(u16_at(&m, 4), RTM_NEWADDR);
        assert_eq!(u16_at(&m, 6), NLM_F_REQUEST | NLM_F_ACK | NLM_F_CREATE | NLM_F_REPLACE);
        assert_eq!(u32_at(&m, 8), 9);
        assert_eq!(m[16], AF_INET);
        assert_eq!(m[17], 24);
        assert_eq!(u32_at(&m, 20), 5);
        assert_eq!(
            attrs(&m, 24),
            vec![
                (IFA_LOCAL, vec![10, 0, 1, 20]),
                (IFA_ADDRESS, vec![10, 0, 1, 20]),
                (IFA_BROADCAST, vec![10, 0, 1, 255]),
            ]
        );
        // /31 and /32 carry no broadcast.
        let m32 = build_new_addr(1, 5, Ipv4Addr::new(10, 0, 1, 20), 32);
        assert_eq!(attrs(&m32, 24).len(), 2);
    }

    #[test]
    fn del_and_dump_layout() {
        let d = build_del_addr(3, 2, Ipv4Addr::new(172, 16, 0, 5), 16);
        assert_eq!(u16_at(&d, 4), RTM_DELADDR);
        assert_eq!(u16_at(&d, 6), NLM_F_REQUEST | NLM_F_ACK);
        assert_eq!(d[17], 16);
        assert_eq!(attrs(&d, 24), vec![(IFA_LOCAL, vec![172, 16, 0, 5])]);

        let g = build_get_addrs(4);
        assert_eq!(g.len(), 24);
        assert_eq!(u16_at(&g, 4), RTM_GETADDR);
        assert_eq!(u16_at(&g, 6), NLM_F_REQUEST | NLM_F_DUMP);
        assert_eq!(g[16], AF_INET);
    }

    #[test]
    fn default_route_layout() {
        let m = build_default_route(11, 6, Ipv4Addr::new(10, 0, 1, 1));
        assert_eq!(u32_at(&m, 0) as usize, m.len());
        assert_eq!(m.len(), 16 + 12 + 8 + 8);
        assert_eq!(u16_at(&m, 4), RTM_NEWROUTE);
        assert_eq!(u16_at(&m, 6), NLM_F_REQUEST | NLM_F_ACK | NLM_F_CREATE | NLM_F_REPLACE);
        assert_eq!(&m[16..24], &[AF_INET, 0, 0, 0, RT_TABLE_MAIN, RTPROT_STATIC, RT_SCOPE_UNIVERSE, RTN_UNICAST]);
        assert_eq!(attrs(&m, 28), vec![(RTA_GATEWAY, vec![10, 0, 1, 1]), (RTA_OIF, 6u32.to_ne_bytes().to_vec())]);
    }

    #[test]
    fn parse_dump_reply() {
        // Two RTM_NEWADDR entries (same layout as a kernel dump reply)
        // followed by NLMSG_DONE.
        let mut buf = build_new_addr(5, 3, Ipv4Addr::new(10, 0, 1, 20), 24);
        buf.extend(build_new_addr(5, 1, Ipv4Addr::new(127, 0, 0, 1), 8));
        buf.extend(Msg::new(NLMSG_DONE, NLM_F_MULTI, 5).body(&0i32.to_ne_bytes()).finish());
        let msgs = split_messages(&buf);
        assert_eq!(msgs.len(), 3);
        assert_eq!(parse_addr_entry(msgs[0].3), Some((3, Ipv4Addr::new(10, 0, 1, 20), 24)));
        assert_eq!(parse_addr_entry(msgs[1].3), Some((1, Ipv4Addr::new(127, 0, 0, 1), 8)));
        assert_eq!(msgs[2].0, NLMSG_DONE);
    }
}
