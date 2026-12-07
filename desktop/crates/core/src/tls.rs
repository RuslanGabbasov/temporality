//! TLS-конфигурация клиента (HTTPS / WSS): native-tls (на macOS — системный
//! Secure Transport), строгая проверка сертификатов по умолчанию.
//!
//! Расширения (env, применяются при создании коннектора):
//! - `TEMPORALITY_TLS_CA=/path/to/ca.pem` — дополнительный корневой сертификат (PEM)
//!   для самоподписанных сертификатов dev/интеграционных стендов;
//! - `TEMPORALITY_TLS_INSECURE=1` — отключить проверку сертификатов. ТОЛЬКО dev:
//!   соединение перестаёт быть защищённым от MITM.

use native_tls::{Certificate, TlsConnector};

use crate::connection::ConnectionError;

/// Параметры TLS-коннектора ([`TlsOptions::connector`]).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct TlsOptions {
    /// Дополнительный корневой сертификат (PEM) — например, самоподписанный.
    pub extra_root_ca: Option<Vec<u8>>,
    /// Отключить проверку сертификатов (dev-режим; по умолчанию `false`).
    pub accept_invalid_certs: bool,
}

impl TlsOptions {
    /// Конфигурация процесса: `TEMPORALITY_TLS_CA`, `TEMPORALITY_TLS_INSECURE`.
    pub fn from_env() -> Self {
        let extra_root_ca = std::env::var("TEMPORALITY_TLS_CA")
            .ok()
            .filter(|path| !path.is_empty())
            .and_then(|path| std::fs::read(path).ok());
        let accept_invalid_certs = matches!(
            std::env::var("TEMPORALITY_TLS_INSECURE").as_deref(),
            Ok("1") | Ok("true")
        );
        Self { extra_root_ca, accept_invalid_certs }
    }

    /// Коннектор с системными корнями (плюс [`Self::extra_root_ca`], если задан).
    pub fn connector(&self) -> Result<TlsConnector, ConnectionError> {
        let mut builder = TlsConnector::builder();
        if let Some(pem) = &self.extra_root_ca {
            let cert = Certificate::from_pem(pem)
                .map_err(|e| ConnectionError::Transport(format!("invalid extra root certificate: {e}")))?;
            builder.add_root_certificate(cert);
        }
        if self.accept_invalid_certs {
            builder.danger_accept_invalid_certs(true);
        }
        builder
            .build()
            .map_err(|e| ConnectionError::Transport(format!("tls connector build failed: {e}")))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testutil;

    #[test]
    fn default_options_build_strict_connector() {
        let connector = TlsOptions::default().connector().expect("connector");
        // Строгий режим: коннектор строится на системных корнях без исключений.
        let _ = connector;
    }

    #[test]
    fn options_with_self_signed_root_build_connector() {
        let options = TlsOptions {
            extra_root_ca: Some(testutil::CERT_PEM.as_bytes().to_vec()),
            accept_invalid_certs: false,
        };
        options.connector().expect("connector with extra root");
    }

    #[test]
    fn insecure_dev_flag_builds_connector() {
        let options = TlsOptions { extra_root_ca: None, accept_invalid_certs: true };
        options.connector().expect("insecure connector");
    }

    #[test]
    fn invalid_pem_root_is_rejected() {
        let options = TlsOptions {
            extra_root_ca: Some(b"not a pem".to_vec()),
            accept_invalid_certs: false,
        };
        assert!(options.connector().is_err());
    }
}
