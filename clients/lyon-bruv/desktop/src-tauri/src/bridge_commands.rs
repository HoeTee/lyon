use crate::capture::{overlay, BeginPointPick};
use crate::{
    config::{self, Settings},
    floating_avatar::{self as avatar, Bot, CaptureMode, Expression, WidgetState},
    tray_and_hotkey as tray,
};
use serde_json::{json, Value};
use std::sync::{Arc, Mutex, RwLock};
use tauri::{AppHandle, Emitter, Manager, State, WebviewWindow};

pub struct Desktop {
    pub settings: Mutex<Settings>,
    pub widget: Mutex<WidgetState>,
    pub origin: Arc<RwLock<url::Origin>>,
}

fn authorized_origin(label: &str, url: &url::Url, configured_server_url: &str) -> bool {
    if !url.username().is_empty() || url.password().is_some() {
        return false;
    }
    if matches!(
        (url.scheme(), url.host_str()),
        ("tauri", Some("localhost")) | ("http", Some("tauri.localhost"))
    ) {
        return url.port().is_none()
            && matches!(label, "widget" | "widget-menu" | "server" | "spotlight");
    }
    label == "main"
        && matches!(url.scheme(), "http" | "https")
        && config::server(configured_server_url).is_ok_and(|server| server.origin() == url.origin())
}

fn require_authorized_origin(
    window: &WebviewWindow,
    configured_server_url: &str,
) -> Result<(), String> {
    let url = window.url().map_err(|_| "Cannot determine window origin")?;
    if !authorized_origin(window.label(), &url, configured_server_url) {
        return Err("Unauthorized window origin".into());
    }
    Ok(())
}

pub(crate) fn authorize(window: &WebviewWindow) -> Result<(), String> {
    let state = window.state::<Desktop>();
    let server_url = state.settings.lock().unwrap().server_url.clone();
    require_authorized_origin(window, &server_url)?;
    // Reading the webview URL can dispatch to the UI thread during a server switch.
    if state.settings.lock().unwrap().server_url != server_url {
        return Err("Server changed during authorization".into());
    }
    Ok(())
}

pub fn allow_server(app: &AppHandle, url: &url::Url) -> Result<(), String> {
    let mut cap: Value =
        serde_json::from_str(include_str!("../capabilities/default.json")).unwrap();
    cap["identifier"] = json!("configured-server");
    cap["remote"]["urls"] = json!([url.origin().ascii_serialization()]);
    app.add_capability(cap.to_string().as_str())
        .map_err(|e| e.to_string())
}

pub fn change(app: &AppHandle, edit: impl FnOnce(&mut Settings)) -> Result<(), String> {
    let state = app.state::<Desktop>();
    let dir = app.path().app_config_dir().map_err(|e| e.to_string())?;
    let mut previous = state.settings.lock().unwrap();
    let mut next = previous.clone();
    edit(&mut next);
    next.validate()?;
    let registration_changed = next.open_at_login != previous.open_at_login
        || next.shortcut_keys != previous.shortcut_keys
        || next.keyboard_shortcut_enabled != previous.keyboard_shortcut_enabled;
    let result = if registration_changed {
        tray::sync(app, &next)
    } else {
        Ok(())
    };
    if let Err(e) = result.and_then(|_| next.save(&dir)) {
        if registration_changed {
            let _ = tray::sync(app, &previous);
        }
        return Err(e);
    }
    state.widget.lock().unwrap().apply(&next);
    *previous = next;
    drop(previous);
    avatar::visibility(app);
    Ok(())
}

pub fn trigger(app: &AppHandle, event: &str) {
    let state = app.state::<Desktop>();
    let auto_voice = state.settings.lock().unwrap().auto_voice_on_pac;
    let id = state.widget.lock().unwrap().bot().id.clone();
    let _ = app.emit_to(
        "main",
        event,
        json!({"botId":id,"autoVoiceOnPac":auto_voice}),
    );
}

#[tauri::command]
pub fn desktop_get_info(window: WebviewWindow) -> Result<Value, String> {
    authorize(&window)?;
    Ok(
        json!({"name":"LyonBot","version":env!("CARGO_PKG_VERSION"),"platform":std::env::consts::OS}),
    )
}

#[tauri::command]
pub fn desktop_get_settings(
    window: WebviewWindow,
    state: State<Desktop>,
) -> Result<Settings, String> {
    authorize(&window)?;
    Ok(state.settings.lock().unwrap().clone())
}

#[tauri::command]
pub fn desktop_update_settings(
    window: WebviewWindow,
    app: AppHandle,
    settings: Value,
) -> Result<(), String> {
    authorize(&window)?;
    let state = app.state::<Desktop>();
    let mut old = serde_json::to_value(state.settings.lock().unwrap().clone()).unwrap();
    let patch = settings.as_object().ok_or("Expected settings object")?;
    old.as_object_mut().unwrap().extend(patch.clone());
    let updated: Settings = serde_json::from_value(old).map_err(|e| e.to_string())?;
    if updated.server_url != state.settings.lock().unwrap().server_url {
        return Err("Use desktop_set_server_url".into());
    }
    change(&app, |s| *s = updated)
}

#[tauri::command]
pub fn desktop_sync_bots(
    window: WebviewWindow,
    state: State<Desktop>,
    mut bots: Vec<Bot>,
) -> Result<(), String> {
    authorize(&window)?;
    let mut ids = std::collections::HashSet::new();
    if bots
        .iter()
        .any(|b| b.id.trim().is_empty() || !ids.insert(b.id.clone()))
    {
        return Err("Missing or duplicate bot ID".into());
    }
    if bots.is_empty() {
        bots.push(Bot::desktop());
    }
    state.widget.lock().unwrap().bots = bots;
    Ok(())
}

#[tauri::command]
pub fn desktop_set_widget_expression(
    window: WebviewWindow,
    state: State<Desktop>,
    expression: Expression,
) -> Result<(), String> {
    authorize(&window)?;
    state.widget.lock().unwrap().expression = expression;
    Ok(())
}

#[tauri::command]
pub fn desktop_set_widget_capture_mode(
    window: WebviewWindow,
    app: AppHandle,
    mode: CaptureMode,
) -> Result<(), String> {
    authorize(&window)?;
    overlay::sync_mode(&app, mode)
}

#[tauri::command]
pub fn desktop_set_server_url(
    app: AppHandle,
    window: WebviewWindow,
    url: String,
) -> Result<(), String> {
    authorize(&window)?;
    let target = config::server(&url)?;
    let state = app.state::<Desktop>();
    if window.label() != "server" && target.origin() != *state.origin.read().unwrap() {
        return Err("Switch origins from the desktop tray".into());
    }
    if overlay::active(&app) {
        return Err("Dismiss Point and Chat before switching servers".into());
    }
    allow_server(&app, &target)?;
    change(&app, |s| s.server_url = target.to_string())?;
    *state.origin.write().unwrap() = target.origin();
    app.get_webview_window("main")
        .ok_or("Missing main window")?
        .navigate(target)
        .map_err(|e| e.to_string())?;
    if window.label() == "server" {
        let _ = window.close();
    }
    tray::focus(&app);
    Ok(())
}

#[tauri::command]
pub fn desktop_open_devtools(window: WebviewWindow, app: AppHandle) -> Result<(), String> {
    authorize(&window)?;
    open_devtools(&app);
    Ok(())
}

pub(crate) fn open_devtools(app: &AppHandle) {
    if let Some(w) = app.get_webview_window("main") {
        tray::focus(app);
        w.open_devtools();
    }
}

#[tauri::command]
pub async fn widget_action(
    window: WebviewWindow,
    app: AppHandle,
    action: String,
    id: Option<String>,
) -> Result<Value, String> {
    authorize(&window)?;
    let state = app.state::<Desktop>();
    if action == "list" {
        let settings = state.settings.lock().unwrap().clone();
        let s = state.widget.lock().unwrap();
        return Ok(
            json!({"bots":s.bots,"selected":s.bot().id,"keys":settings.shortcut_keys,"enabled":settings.keyboard_shortcut_enabled}),
        );
    }
    if let Some(menu) = app.get_webview_window("widget-menu") {
        let _ = menu.hide();
    }
    match action.as_str() {
        "menu" => avatar::show_menu(&app)?,
        "down" => {
            avatar::drag(&app, true)?;
        }
        "up" => {
            let p = avatar::drag(&app, false)?;
            change(&app, |s| s.widget_center = p)?;
        }
        "cancel" => {
            avatar::drag(&app, false)?;
        }
        "pac" => overlay::launch(&app, false)?,
        "voice" => overlay::launch(&app, true)?,
        "bind" => change(&app, |s| s.widget_bound_bot_id = id)?,
        "hide" => change(&app, |s| s.show_on_desktop = false)?,
        "open" => tray::focus(&app),
        "settings" => {
            tray::focus(&app);
            trigger(&app, "desktop-settings");
        }
        "dismiss" => (),
        _ => return Err("Unknown widget action".into()),
    }
    Ok(Value::Null)
}
#[tauri::command]
pub async fn begin_point_pick(
    window: WebviewWindow,
    app: AppHandle,
    request: BeginPointPick,
) -> Result<(), String> {
    authorize(&window)?;
    overlay::begin(&app, request, false)
}
#[tauri::command]
pub async fn cancel_point_pick(
    window: WebviewWindow,
    app: AppHandle,
    request_id: Option<String>,
) -> Result<(), String> {
    authorize(&window)?;
    overlay::cancel(&app, request_id.as_deref());
    Ok(())
}
#[cfg(test)]
mod tests {
    use super::*;
    use url::Url;

    #[test]
    fn static_remote_access_is_only_for_the_default_server() {
        let cap: Value =
            serde_json::from_str(include_str!("../capabilities/default.json")).unwrap();
        let default = config::server(config::DEFAULT_SERVER).unwrap();
        assert_eq!(
            cap["remote"]["urls"],
            json!([default.origin().ascii_serialization()])
        );
    }

    #[test]
    fn remote_access_requires_the_exact_http_origin() {
        let configured = "https://app.example.org:8443/start";
        let allowed = |raw: &str| authorized_origin("main", &Url::parse(raw).unwrap(), configured);
        assert!(allowed("https://APP.example.org:8443/chat?view=1#bot"));
        for raw in [
            "https://other.example.org:8443/",
            "https://app.example.org:8444/",
            "http://app.example.org:8443/",
            "https://other.example.org/https://app.example.org:8443/start",
            "https://app.example.org:8443@other.example.org/",
            "blob:https://app.example.org:8443/id",
        ] {
            assert!(!allowed(raw), "unexpected access for {raw}");
        }
    }

    #[test]
    fn switching_server_revokes_the_previous_origin() {
        let mut settings = Settings::default();
        let old = Url::parse(&settings.server_url).unwrap();
        let new = Url::parse("http://127.0.0.1:8080/").unwrap();
        assert!(authorized_origin("main", &old, &settings.server_url));
        assert!(!authorized_origin("main", &new, &settings.server_url));
        settings.server_url = new.to_string();
        assert!(!authorized_origin("main", &old, &settings.server_url));
        assert!(authorized_origin("main", &new, &settings.server_url));
    }

    #[test]
    fn internal_origins_are_limited_to_local_windows() {
        for raw in [
            "tauri://localhost/widget.html",
            "http://tauri.localhost/server.html",
        ] {
            let url = Url::parse(raw).unwrap();
            for label in ["widget", "widget-menu", "server", "spotlight"] {
                assert!(authorized_origin(label, &url, config::DEFAULT_SERVER));
            }
            assert!(!authorized_origin("main", &url, config::DEFAULT_SERVER));
        }
        for raw in [
            "tauri://other/",
            "http://tauri.localhost:8080/",
            config::DEFAULT_SERVER,
        ] {
            assert!(!authorized_origin(
                "server",
                &Url::parse(raw).unwrap(),
                config::DEFAULT_SERVER
            ));
        }
    }
}
