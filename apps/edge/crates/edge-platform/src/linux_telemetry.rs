//! The unprivileged, bounded Linux measurements that an Edge player may report.
//! Only classes and numeric gauges leave this module. No addresses, interface
//! names, SSIDs, identifiers, raw sysfs or credentials are logged or returned.
use std::fs::{self, File};
use std::io::Read;
use std::path::Path;

#[derive(Default, Debug, PartialEq, Eq)]
pub struct LinuxTelemetry {
    pub link: Option<&'static str>,
    pub wifi_dbm: Option<i32>,
    pub wifi_mbps: Option<i32>,
    pub power: Option<&'static str>,
    pub battery_percent: Option<i32>,
}

pub fn read() -> LinuxTelemetry {
    #[cfg(target_os = "linux")]
    {
        from_roots(Path::new("/proc/net"), Path::new("/sys/class"))
    }
    #[cfg(not(target_os = "linux"))]
    {
        LinuxTelemetry::default()
    }
}

fn text(path: &Path, limit: u64) -> Option<String> {
    let mut bytes = Vec::new();
    File::open(path).ok()?.take(limit + 1).read_to_end(&mut bytes).ok()?;
    if bytes.len() as u64 > limit {
        return None;
    }
    String::from_utf8(bytes).ok()
}

fn component(name: &str) -> bool {
    !name.is_empty()
        && name.len() <= 64
        && name != "."
        && name != ".."
        && name.bytes().all(|b| b.is_ascii_alphanumeric() || b"_.:-".contains(&b))
}

fn decimal(value: &str) -> Option<u64> {
    let s = value.trim();
    if s.is_empty() || !s.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    s.parse().ok()
}

fn active_interface(route: &str) -> Option<&str> {
    let mut best = None;
    for line in route.lines().skip(1) {
        let mut fields = line.split_ascii_whitespace();
        let (
            Some(name),
            Some("00000000"),
            Some(_gateway),
            Some(flags),
            Some(_ref),
            Some(_used),
            Some(metric),
            Some("00000000"),
        ) = (
            fields.next(),
            fields.next(),
            fields.next(),
            fields.next(),
            fields.next(),
            fields.next(),
            fields.next(),
            fields.next(),
        )
        else {
            continue;
        };
        if !component(name) || flags.is_empty() || !flags.bytes().all(|v| v.is_ascii_hexdigit()) {
            continue;
        }
        let (Ok(flags), Some(metric)) = (u32::from_str_radix(flags, 16), decimal(metric)) else { continue };
        // UP but not REJECT. A point-to-point default need not have GATEWAY.
        if flags & 1 != 0 && flags & 0x200 == 0 && best.is_none_or(|(current, _)| metric < current) {
            best = Some((metric, name));
        }
    }
    best.map(|(_, name)| name)
}

fn link_type(name: &str, is_wireless: bool) -> &'static str {
    if is_wireless || name.starts_with("wl") {
        "wifi"
    } else if name.starts_with("en") || name.starts_with("eth") || name.starts_with("em") {
        "ethernet"
    } else if name.starts_with("ww") || name.starts_with("ppp") || name.starts_with("usb") {
        "cellular"
    } else if name == "lo" {
        "other"
    } else {
        "unknown"
    }
}

fn signal(table: &str, interface: &str) -> Option<i32> {
    for line in table.lines() {
        let Some((name, data)) = line.split_once(':') else { continue };
        if name.trim() != interface {
            continue;
        }
        let field = data.split_ascii_whitespace().nth(2)?;
        let raw = field.strip_suffix('.').unwrap_or(field);
        let mut n: f64 = raw.parse().ok()?;
        if n > 0.0 {
            n -= 256.0;
        }
        if !(-120.0..=0.0).contains(&n) {
            return None;
        }
        return Some((n + 0.5).floor() as i32);
    }
    None
}

fn power(root: &Path) -> (Option<&'static str>, Option<i32>) {
    const LIMIT: usize = 64;
    let Ok(entries) = fs::read_dir(root) else { return (None, None) };
    let mut entries: Vec<_> = entries.take(LIMIT + 1).collect();
    if entries.len() > LIMIT {
        return (None, None);
    }
    entries.sort_by_key(|e| e.as_ref().ok().map(|e| e.file_name()));
    let (mut saw, mut mains, mut ups, mut battery) = (false, None, false, None);
    for e in entries.into_iter().flatten() {
        let Some(name) = e.file_name().to_str().map(str::to_owned) else { continue };
        if !component(&name) {
            continue;
        }
        let dir = root.join(name);
        let Some(kind) = text(&dir.join("type"), 64) else { continue };
        let kind = kind.trim();
        if kind.is_empty() {
            continue;
        }
        saw = true;
        let online = || {
            text(&dir.join("online"), 8).and_then(|v| match v.trim() {
                "1" => Some(true),
                "0" => Some(false),
                _ => None,
            })
        };
        match kind {
            "Mains" => {
                let v = online();
                // All visible adapters must be explicitly offline before that fact is reported.
                mains = Some(match (mains, v) {
                    (Some(Some(true)), _) | (_, Some(true)) => Some(true),
                    (Some(None), _) | (_, None) => None,
                    _ => Some(false),
                });
            }
            "UPS" => ups |= online() == Some(true),
            "Battery" if battery.is_none() => {
                let pct =
                    text(&dir.join("capacity"), 16).and_then(|v| decimal(&v)).filter(|v| *v <= 100).map(|v| v as i32);
                let discharging = text(&dir.join("status"), 64).is_some_and(|v| v.trim() == "Discharging");
                battery = Some((pct, discharging));
            }
            _ => {}
        }
    }
    let source = if ups {
        Some("ups")
    } else if mains == Some(Some(true)) {
        Some("mains")
    } else if battery.is_some() && (mains == Some(Some(false)) || (mains.is_none() && battery.is_some_and(|(_, d)| d)))
    {
        Some("battery")
    } else if saw {
        Some("unknown")
    } else {
        None
    };
    (source, battery.and_then(|(pct, _)| pct))
}

fn from_roots(proc_net: &Path, sys_class: &Path) -> LinuxTelemetry {
    let (power, battery_percent) = power(&sys_class.join("power_supply"));
    let mut out = LinuxTelemetry { power, battery_percent, ..LinuxTelemetry::default() };
    let Some(routes) = text(&proc_net.join("route"), 65536) else { return out };
    let Some(name) = active_interface(&routes) else {
        out.link = Some("unknown");
        return out;
    };
    let dir = sys_class.join("net").join(name);
    out.link = Some(link_type(name, dir.join("wireless").is_dir()));
    if out.link == Some("wifi") {
        out.wifi_dbm = text(&proc_net.join("wireless"), 32768).and_then(|v| signal(&v, name));
        out.wifi_mbps = text(&dir.join("speed"), 32)
            .and_then(|v| decimal(&v))
            .filter(|v| (1..=1_000_000).contains(v))
            .map(|v| v as i32);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::PathBuf;
    use std::sync::atomic::{AtomicU64, Ordering};
    static NEXT: AtomicU64 = AtomicU64::new(0);
    struct Fixture(PathBuf);
    impl Fixture {
        fn new() -> Self {
            let p = std::env::temp_dir().join(format!(
                "tc-edge-gauges-{}-{}",
                std::process::id(),
                NEXT.fetch_add(1, Ordering::Relaxed)
            ));
            fs::create_dir(&p).unwrap();
            Self(p)
        }
        fn put(&self, p: &str, v: &str) {
            let p = self.0.join(p);
            fs::create_dir_all(p.parent().unwrap()).unwrap();
            fs::write(p, v).unwrap();
        }
        fn read(&self) -> LinuxTelemetry {
            from_roots(&self.0.join("proc"), &self.0.join("sys"))
        }
    }
    impl Drop for Fixture {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }
    const H: &str = "Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n";
    fn route(name: &str, flags: &str, metric: &str) -> String {
        format!("{name} 00000000 0100007F {flags} 0 0 {metric} 00000000 0 0 0\n")
    }
    #[test]
    fn lowest_eligible_real_default_not_first_interface() {
        let f = Fixture::new();
        f.put(
            "proc/route",
            &(H.to_owned()
                + &route("eth0", "0003", "900")
                + &route("down", "0000", "0")
                + &route("rejected", "0201", "0")
                + &route("badflag", "0001junk", "0")
                + &route("badmetric", "0001", "0x1")
                + &route("../escape", "0001", "0")
                + &route("private-interface", "0001", "2")
                + &route("later", "0001", "2")),
        );
        f.put("sys/net/private-interface/wireless/marker", "");
        f.put("proc/wireless", "else: 0000 50. -10. -88.\n private-interface: 0000 50. 201. -88.\n");
        f.put("sys/net/private-interface/speed", "72\n");
        assert_eq!(
            f.read(),
            LinuxTelemetry {
                link: Some("wifi"),
                wifi_dbm: Some(-55),
                wifi_mbps: Some(72),
                ..LinuxTelemetry::default()
            }
        );
        assert!(!format!("{:?}", f.read()).contains("private-interface"));
    }
    #[test]
    fn malformed_or_missing_measurements_are_not_zero() {
        let f = Fixture::new();
        assert_eq!(f.read(), LinuxTelemetry::default());
        f.put("proc/route", H);
        assert_eq!(f.read().link, Some("unknown"));
        f.put("proc/route", &(H.to_owned() + &route("wlan0", "0003", "8")));
        for v in ["-1", "125.5", "300junk", "1000001", "0"] {
            f.put("sys/net/wlan0/speed", v);
            assert_eq!(f.read().wifi_mbps, None);
        }
        f.put("proc/wireless", "wlan0: 0000 0. 50. -88.");
        assert_eq!(f.read().wifi_dbm, None);
        f.put("proc/route", &"x".repeat(65537));
        assert_eq!(f.read().link, None);
    }
    #[test]
    fn wired_and_cellular_do_not_report_an_unrelated_radio() {
        let f = Fixture::new();
        f.put("proc/wireless", "wlan2: 0000 55. -43. -88.");
        for (name, expected) in [("enp3s0", "ethernet"), ("ppp0", "cellular"), ("lo", "other"), ("bridge", "unknown")] {
            f.put("proc/route", &(H.to_owned() + &route(name, "0001", "0")));
            let v = f.read();
            assert_eq!((v.link, v.wifi_mbps, v.wifi_dbm), (Some(expected), None, None));
        }
    }
    #[test]
    fn discharging_without_an_adapter_and_ups_precedence() {
        let f = Fixture::new();
        f.put("sys/power_supply/BAT0/type", "Battery");
        f.put("sys/power_supply/BAT0/capacity", "35");
        f.put("sys/power_supply/BAT0/status", "Discharging");
        assert_eq!((f.read().power, f.read().battery_percent), (Some("battery"), Some(35)));
        f.put("sys/power_supply/BAT0/status", "Charging");
        assert_eq!(f.read().power, Some("unknown"));
        f.put("sys/power_supply/AC/type", "Mains");
        f.put("sys/power_supply/AC/online", "?");
        assert_eq!(f.read().power, Some("unknown"));
        f.put("sys/power_supply/AC/online", "0");
        assert_eq!(f.read().power, Some("battery"));
        f.put("sys/power_supply/AC/online", "1");
        assert_eq!(f.read().power, Some("mains"));
        f.put("sys/power_supply/UPS/type", "UPS");
        f.put("sys/power_supply/UPS/online", "1");
        assert_eq!(f.read().power, Some("ups"));
        f.put("sys/power_supply/BAT0/capacity", "101");
        assert_eq!(f.read().battery_percent, None);
    }
}
