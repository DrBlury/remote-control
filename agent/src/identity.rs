//! Agent identity: certificate fingerprint and host facts.

use std::path::Path;

use anyhow::{Context, Result};
use sha2::{Digest, Sha256};

/// Returns the hex SHA-256 of the DER encoding of the first certificate in
/// `path`. The control plane binds the agent id to this fingerprint.
pub fn certificate_fingerprint(path: &Path) -> Result<String> {
    let pem_bytes =
        std::fs::read(path).with_context(|| format!("read cert file {}", path.display()))?;
    let blocks = pem::parse_many(&pem_bytes).context("decode PEM cert")?;
    let cert = blocks
        .iter()
        .find(|block| block.tag() == "CERTIFICATE")
        .context("no CERTIFICATE block in cert file")?;
    Ok(hex::encode(Sha256::digest(cert.contents())))
}

/// Host facts reported in the hello, using Go's OS/arch names so agents of
/// either implementation look the same in the control plane.
pub struct HostInfo {
    pub hostname: String,
    pub os: &'static str,
    pub arch: &'static str,
}

pub fn current_host_info() -> HostInfo {
    HostInfo {
        hostname: gethostname::gethostname().to_string_lossy().into_owned(),
        os: go_os(std::env::consts::OS),
        arch: go_arch(std::env::consts::ARCH),
    }
}

fn go_os(os: &'static str) -> &'static str {
    match os {
        "macos" => "darwin",
        other => other,
    }
}

fn go_arch(arch: &'static str) -> &'static str {
    match arch {
        "x86_64" => "amd64",
        "aarch64" => "arm64",
        "x86" => "386",
        "powerpc64" => "ppc64",
        "loongarch64" => "loong64",
        other => other,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn maps_platform_names_like_go() {
        assert_eq!(go_os("macos"), "darwin");
        assert_eq!(go_os("linux"), "linux");
        assert_eq!(go_arch("x86_64"), "amd64");
        assert_eq!(go_arch("aarch64"), "arm64");
    }

    #[test]
    fn fingerprints_der_bytes() {
        let dir = tempfile::tempdir().unwrap();
        let key = rcgen::KeyPair::generate().unwrap();
        let cert = rcgen::CertificateParams::new(vec!["agent".into()])
            .unwrap()
            .self_signed(&key)
            .unwrap();
        let path = dir.path().join("agent.crt");
        std::fs::write(&path, cert.pem()).unwrap();
        let expected = hex::encode(Sha256::digest(cert.der()));
        assert_eq!(certificate_fingerprint(&path).unwrap(), expected);
    }
}
