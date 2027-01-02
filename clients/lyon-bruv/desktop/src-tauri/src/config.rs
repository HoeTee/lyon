use serde::{Deserialize, Serialize};
use std::{fs, path::Path};
use url::Url;

pub const DEFAULT_SERVER: &str = "https://king-ly-u-1.tailcb461f.ts.net:8443/";

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(default, deny_unknown_fields)]
pub struct Settings {
    pub server_url: String,
    pub keyboard_shortcut_enabled: bool,
    pub shortcut_keys: String,
    pub show_on_desktop: bool,
    pub open_at_login: bool,
    pub auto_voice_on_pac: bool,
    pub widget_bound_bot_id: Option<String>,
    // Physical screen coordinates, including negative secondary monitor offsets.
    pub widget_center: Option<(f64, f64)>,
}

impl Default for Settings {
    fn default() -> Self {
        Self {
            server_url: DEFAULT_SERVER.into(),
            keyboard_shortcut_enabled: true,
            shortcut_keys: "Alt+Space".into(),
            show_on_desktop: true,
            open_at_login: false,
            auto_voice_on_pac: false,
            widget_bound_bot_id: None,
            widget_center: None,
        }
    }
}

pub fn server(raw: &str) -> Result<Url, String> {
    let raw = raw.trim();
    let url = Url::parse(raw).map_err(|_| "Invalid server URL")?;
    if !matches!(url.scheme(), "https" | "http")
        || !url.has_host()
        || !url.username().is_empty()
        || url.password().is_some()
        || url.query().is_some()
        || url.fragment().is_some()
        || raw.contains(['\\', '\n', '\r', '\t'])
        || !raw.contains("://")
    {
        return Err("Use an HTTP(S) server URL without credentials, query or fragment".into());
    }
    Ok(url)
}

impl Settings {
    pub fn validate(&mut self) -> Result<(), String> {
        self.server_url = server(&self.server_url)?.into();
        if self
            .shortcut_keys
            .parse::<tauri_plugin_global_shortcut::Shortcut>()
            .is_err()
            || self
                .widget_center
                .is_some_and(|(x, y)| !x.is_finite() || !y.is_finite())
            || self
                .widget_bound_bot_id
                .as_ref()
                .is_some_and(|id| id.trim().is_empty())
        {
            return Err("Invalid shortcut, bot ID or widget position".into());
        }
        Ok(())
    }

    pub fn load(dir: &Path) -> Result<Self, String> {
        let mut settings: Self = match fs::read(dir.join("desktop.json")) {
            Ok(data) => serde_json::from_slice(&data).map_err(|e| e.to_string())?,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Self::default(),
            Err(e) => return Err(e.to_string()),
        };
        settings.validate()?;
        Ok(settings)
    }

    pub fn save(&mut self, dir: &Path) -> Result<(), String> {
        self.validate()?;
        let bytes = serde_json::to_vec_pretty(self).map_err(|e| e.to_string())?;
        let tmp = dir.join("desktop.json.tmp");
        fs::create_dir_all(dir)
            .and_then(|_| fs::write(&tmp, bytes))
            .and_then(|_| fs::rename(tmp, dir.join("desktop.json")))
            .map_err(|e| e.to_string())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn sanitizes_server() {
        for url in [
            "javascript:alert(1)",
            "file:///tmp",
            "ftp://example.org",
            "https://",
            "https://a:b@host",
            "https://host/?key=x",
            "data:,x",
        ] {
            assert!(server(url).is_err());
        }
        assert_eq!(
            server(" https://LOCALHOST:443 ").unwrap().as_str(),
            "https://localhost/"
        );
        assert!(server("http://127.0.0.1:1234/path").is_ok());
    }
    #[test]
    fn persistence_and_validation() {
        let dir = std::env::temp_dir().join(format!("lyon-test-{}", std::process::id()));
        let mut s = Settings::load(&dir).unwrap();
        assert_eq!(s, Settings::default());
        s.widget_center = Some((-100.25, 20.));
        s.widget_bound_bot_id = Some("mint".into());
        s.save(&dir).unwrap();
        assert_eq!(Settings::load(&dir).unwrap(), s);
        s.shortcut_keys = "bad-key".into();
        assert!(s.save(&dir).is_err());
        fs::write(dir.join("desktop.json"), r#"{"server_url":"file:///"}"#).unwrap();
        assert!(Settings::load(&dir).is_err());
        fs::remove_dir_all(dir).unwrap();
    }
}
