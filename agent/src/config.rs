//! Agent configuration, read from environment variables.
//!
//! Every setting has a default that can be baked in at compile time through a
//! `RC_DEFAULT_*` environment variable (used by the profile-driven builder),
//! for example `RC_DEFAULT_CONTROL_PLANE_ADDR=cp.example.com:8443 cargo build`.

use std::collections::HashMap;
use std::path::PathBuf;
use std::time::Duration;

use anyhow::{Result, bail};

/// Compile-time default for a setting, falling back to `$fallback`.
macro_rules! build_default {
    ($name:literal, $fallback:expr) => {
        match option_env!($name) {
            Some(value) if !value.is_empty() => value,
            _ => $fallback,
        }
    };
}

pub const DEFAULT_CONTROL_PLANE_ADDR: &str =
    build_default!("RC_DEFAULT_CONTROL_PLANE_ADDR", "localhost:8443");
pub const DEFAULT_AGENT_VERSION: &str =
    build_default!("RC_DEFAULT_AGENT_VERSION", env!("CARGO_PKG_VERSION"));
pub const DEFAULT_API_VERSION: &str = build_default!("RC_DEFAULT_API_VERSION", "v1");
const DEFAULT_HEARTBEAT_INTERVAL: &str = build_default!("RC_DEFAULT_HEARTBEAT_INTERVAL", "5s");
const DEFAULT_RECONNECT_BASE: &str = build_default!("RC_DEFAULT_RECONNECT_BASE", "1s");
const DEFAULT_RECONNECT_MAX: &str = build_default!("RC_DEFAULT_RECONNECT_MAX", "60s");
const DEFAULT_RECONNECT_JITTER: &str = build_default!("RC_DEFAULT_RECONNECT_JITTER", "0.25");
const DEFAULT_CHECKPOINT_PATH: &str = build_default!("RC_DEFAULT_CHECKPOINT_PATH", "");
const DEFAULT_CA_CERT_PATH: &str = build_default!("RC_DEFAULT_CA_CERT_PATH", "");
const DEFAULT_AGENT_CERT_PATH: &str = build_default!("RC_DEFAULT_AGENT_CERT_PATH", "");
const DEFAULT_AGENT_KEY_PATH: &str = build_default!("RC_DEFAULT_AGENT_KEY_PATH", "");
const DEFAULT_LABELS: &str = build_default!("RC_DEFAULT_LABELS", "");
const DEFAULT_MAX_CONCURRENT_JOBS: &str = build_default!("RC_DEFAULT_MAX_CONCURRENT_JOBS", "4");
const DEFAULT_DISABLED_FEATURES: &str = build_default!("RC_DEFAULT_DISABLED_FEATURES", "");

#[derive(Clone, Debug)]
pub struct Config {
    pub control_plane_address: String,
    pub agent_id: String,
    pub agent_version: String,
    pub api_version: String,

    pub ca_cert_file: PathBuf,
    pub client_cert_file: PathBuf,
    pub client_key_file: PathBuf,

    pub heartbeat_interval: Duration,
    pub backoff_base: Duration,
    pub backoff_max: Duration,
    pub backoff_jitter: f64,

    pub checkpoint_path: PathBuf,

    /// Reported to the control plane for display and targeting.
    pub labels: HashMap<String, String>,

    /// Jobs that may run at the same time; further jobs are rejected as busy.
    pub max_concurrent_jobs: usize,
    /// Interactive features this host refuses: any of "terminal", "files"
    /// and "desktop".
    pub disabled_features: Vec<String>,
}

impl Config {
    /// Loads the configuration from the process environment.
    pub fn from_env() -> Result<Self> {
        Self::from_lookup(|name| std::env::var(name).ok())
    }

    /// Loads the configuration through `lookup`, which returns the value of an
    /// environment variable. Empty values count as unset.
    pub fn from_lookup(lookup: impl Fn(&str) -> Option<String>) -> Result<Self> {
        let get = |name: &str, fallback: &str| -> String {
            match lookup(name) {
                Some(value) if !value.is_empty() => value,
                _ => fallback.to_string(),
            }
        };
        let duration = |name: &str, fallback: &str, hard: Duration| -> Duration {
            lookup(name)
                .filter(|v| !v.is_empty())
                .and_then(|v| parse_duration(&v))
                .or_else(|| parse_duration(fallback))
                .unwrap_or(hard)
        };

        let hostname = gethostname::gethostname().to_string_lossy().into_owned();
        let checkpoint_fallback = if DEFAULT_CHECKPOINT_PATH.is_empty() {
            home_dir()
                .join(".remote-controller")
                .join("checkpoint.json")
        } else {
            PathBuf::from(DEFAULT_CHECKPOINT_PATH)
        };

        let jitter = lookup("RECONNECT_JITTER")
            .filter(|v| !v.is_empty())
            .and_then(|v| v.parse::<f64>().ok())
            .or_else(|| DEFAULT_RECONNECT_JITTER.parse().ok())
            .unwrap_or(0.25);

        let max_concurrent_jobs = get("MAX_CONCURRENT_JOBS", DEFAULT_MAX_CONCURRENT_JOBS)
            .parse::<usize>()
            .ok()
            .filter(|n| *n >= 1)
            .unwrap_or(4);

        let config = Config {
            control_plane_address: get("CONTROL_PLANE_ADDR", DEFAULT_CONTROL_PLANE_ADDR),
            agent_id: get("AGENT_ID", &hostname),
            agent_version: get("AGENT_VERSION", DEFAULT_AGENT_VERSION),
            api_version: get("API_VERSION", DEFAULT_API_VERSION),
            ca_cert_file: PathBuf::from(get("CA_CERT_FILE", DEFAULT_CA_CERT_PATH)),
            client_cert_file: PathBuf::from(get("AGENT_CERT_FILE", DEFAULT_AGENT_CERT_PATH)),
            client_key_file: PathBuf::from(get("AGENT_KEY_FILE", DEFAULT_AGENT_KEY_PATH)),
            heartbeat_interval: duration(
                "HEARTBEAT_INTERVAL",
                DEFAULT_HEARTBEAT_INTERVAL,
                Duration::from_secs(5),
            ),
            backoff_base: duration(
                "RECONNECT_BASE",
                DEFAULT_RECONNECT_BASE,
                Duration::from_secs(1),
            ),
            backoff_max: duration(
                "RECONNECT_MAX",
                DEFAULT_RECONNECT_MAX,
                Duration::from_secs(60),
            ),
            backoff_jitter: jitter,
            checkpoint_path: PathBuf::from(get(
                "CHECKPOINT_PATH",
                &checkpoint_fallback.to_string_lossy(),
            )),
            labels: parse_labels(&get("AGENT_LABELS", DEFAULT_LABELS))?,
            max_concurrent_jobs,
            disabled_features: parse_features(&get(
                "AGENT_DISABLED_FEATURES",
                DEFAULT_DISABLED_FEATURES,
            ))?,
        };

        if config.control_plane_address.is_empty() {
            bail!("CONTROL_PLANE_ADDR is required");
        }
        if config.agent_id.is_empty() {
            bail!("AGENT_ID is required");
        }
        if config.ca_cert_file.as_os_str().is_empty()
            || config.client_cert_file.as_os_str().is_empty()
            || config.client_key_file.as_os_str().is_empty()
        {
            bail!("CA_CERT_FILE, AGENT_CERT_FILE, and AGENT_KEY_FILE are required");
        }
        if config.heartbeat_interval.is_zero() {
            bail!("HEARTBEAT_INTERVAL must be greater than zero");
        }
        Ok(config)
    }
}

/// Parses a comma-separated list of interactive features.
pub fn parse_features(raw: &str) -> Result<Vec<String>> {
    let mut features = Vec::new();
    for item in raw.split(',').map(str::trim).filter(|s| !s.is_empty()) {
        let feature = item.to_ascii_lowercase();
        if !crate::session::KNOWN_FEATURES.contains(&feature.as_str()) {
            bail!(
                "AGENT_DISABLED_FEATURES: unknown feature {item:?} (expected terminal, files or desktop)"
            );
        }
        if !features.contains(&feature) {
            features.push(feature);
        }
    }
    Ok(features)
}

/// Parses `"key=value,key2=value2"` into a map.
pub fn parse_labels(raw: &str) -> Result<HashMap<String, String>> {
    let mut labels = HashMap::new();
    for pair in raw.split(',') {
        let pair = pair.trim();
        if pair.is_empty() {
            continue;
        }
        let Some((key, value)) = pair.split_once('=') else {
            bail!("invalid AGENT_LABELS entry {pair:?}: expected key=value");
        };
        let key = key.trim();
        if key.is_empty() {
            bail!("invalid AGENT_LABELS entry {pair:?}: expected key=value");
        }
        if key.len() > 63 || value.len() > 255 {
            bail!("invalid AGENT_LABELS entry {pair:?}: key or value too long");
        }
        labels.insert(key.to_string(), value.trim().to_string());
    }
    Ok(labels)
}

/// Parses a Go-style duration such as `"5s"`, `"1m30s"`, `"250ms"` or `"1.5h"`.
pub fn parse_duration(raw: &str) -> Option<Duration> {
    let s = raw.trim();
    if s.is_empty() {
        return None;
    }
    if s == "0" {
        return Some(Duration::ZERO);
    }
    let mut total = 0f64;
    let mut rest = s;
    while !rest.is_empty() {
        let number_len = rest
            .find(|c: char| !(c.is_ascii_digit() || c == '.'))
            .unwrap_or(rest.len());
        if number_len == 0 {
            return None;
        }
        let value: f64 = rest[..number_len].parse().ok()?;
        rest = &rest[number_len..];
        let unit_len = rest
            .find(|c: char| c.is_ascii_digit() || c == '.')
            .unwrap_or(rest.len());
        let seconds_per_unit = match &rest[..unit_len] {
            "ns" => 1e-9,
            "us" | "µs" | "μs" => 1e-6,
            "ms" => 1e-3,
            "s" => 1.0,
            "m" => 60.0,
            "h" => 3600.0,
            _ => return None,
        };
        rest = &rest[unit_len..];
        total += value * seconds_per_unit;
    }
    Duration::try_from_secs_f64(total).ok()
}

fn home_dir() -> PathBuf {
    std::env::var_os("HOME")
        .or_else(|| std::env::var_os("USERPROFILE"))
        .map(PathBuf::from)
        .unwrap_or_else(|| PathBuf::from("."))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn lookup<'a>(pairs: &'a [(&'a str, &'a str)]) -> impl Fn(&str) -> Option<String> + 'a {
        move |name| {
            pairs
                .iter()
                .find(|(k, _)| *k == name)
                .map(|(_, v)| v.to_string())
        }
    }

    #[test]
    fn parses_labels() {
        let labels = parse_labels(" env = prod , role=web,, empty= ").unwrap();
        assert_eq!(labels.get("env").map(String::as_str), Some("prod"));
        assert_eq!(labels.get("role").map(String::as_str), Some("web"));
        assert_eq!(labels.get("empty").map(String::as_str), Some(""));
        assert_eq!(labels.len(), 3);
        assert!(parse_labels("novalue").is_err());
        assert!(parse_labels("=x").is_err());
        assert!(parse_labels(&format!("{}=x", "k".repeat(64))).is_err());
        assert!(parse_labels("").unwrap().is_empty());
    }

    #[test]
    fn parses_go_durations() {
        assert_eq!(parse_duration("5s"), Some(Duration::from_secs(5)));
        assert_eq!(parse_duration("250ms"), Some(Duration::from_millis(250)));
        assert_eq!(parse_duration("1m30s"), Some(Duration::from_secs(90)));
        assert_eq!(parse_duration("1.5h"), Some(Duration::from_secs(5400)));
        assert_eq!(
            parse_duration("168h"),
            Some(Duration::from_secs(168 * 3600))
        );
        assert_eq!(parse_duration("0"), Some(Duration::ZERO));
        assert_eq!(parse_duration("5"), None);
        assert_eq!(parse_duration("5x"), None);
        assert_eq!(parse_duration("s"), None);
        assert_eq!(parse_duration(""), None);
    }

    #[test]
    fn loads_with_defaults_and_validates() {
        let config = Config::from_lookup(lookup(&[
            ("AGENT_ID", "a1"),
            ("CA_CERT_FILE", "/ca"),
            ("AGENT_CERT_FILE", "/cert"),
            ("AGENT_KEY_FILE", "/key"),
            ("HEARTBEAT_INTERVAL", "bogus"),
            ("RECONNECT_MAX", "2m"),
            ("AGENT_LABELS", "env=dev"),
            ("MAX_CONCURRENT_JOBS", "0"),
        ]))
        .unwrap();
        assert_eq!(config.agent_id, "a1");
        assert_eq!(config.control_plane_address, DEFAULT_CONTROL_PLANE_ADDR);
        assert_eq!(
            config.heartbeat_interval,
            Duration::from_secs(5),
            "invalid values fall back"
        );
        assert_eq!(config.backoff_max, Duration::from_secs(120));
        assert_eq!(config.labels.get("env").map(String::as_str), Some("dev"));
        assert_eq!(
            config.max_concurrent_jobs, 4,
            "zero falls back to the default"
        );

        let missing_certs = Config::from_lookup(lookup(&[("AGENT_ID", "a1")]));
        assert!(missing_certs.is_err());
    }
}
