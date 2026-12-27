use std::io;

use tokio_rustls::rustls::{CertificateError, Error};

use super::tls_cause;

#[test]
fn a_certificate_error_wrapped_in_io_is_a_tls_failure() {
    let error = io::Error::other(Error::InvalidCertificate(CertificateError::UnknownIssuer));
    assert!(tls_cause(&error));
}

#[test]
fn a_tls_handshake_failure_survives_the_connector_io_wrapper() {
    let handshake = io::Error::new(
        io::ErrorKind::InvalidData,
        Error::InvalidCertificate(CertificateError::UnknownIssuer),
    );
    assert!(tls_cause(&io::Error::other(handshake)));
}

#[rstest::rstest]
#[case::gone(410, false)]
#[case::too_large(413, false)]
#[case::rate_limited(429, true)]
#[case::unavailable(503, true)]
fn permanent_rejections_are_skipped(#[case] status: u16, #[case] retry: bool) {
    let status = reqwest::StatusCode::from_u16(status).unwrap();
    assert_eq!(super::rejected(status).retry, retry);
}

#[tokio::test]
async fn only_an_explicit_opt_in_pins_a_loopback_address() {
    let host = url::Host::Ipv6(std::net::Ipv6Addr::LOCALHOST);
    let hooks = super::Webhooks::new();
    assert_eq!(hooks.pinned(&host, 8443).await, Err(super::REFUSED));

    let pinned = hooks
        .allow_private_addresses()
        .pinned(&host, 8443)
        .await
        .unwrap();
    assert_eq!(
        pinned,
        ["[::1]:8443".parse::<std::net::SocketAddr>().unwrap()]
    );
}
