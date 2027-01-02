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
pub fn desktop_get_info() -> Value {
    json!({"name":"LyonBot","version":env!("CARGO_PKG_VERSION"),"platform":std::env::consts::OS})
}

#[tauri::command]
pub fn desktop_get_settings(state: State<Desktop>) -> Settings {
    state.settings.lock().unwrap().clone()
}

#[tauri::command]
pub fn desktop_update_settings(app: AppHandle, settings: Value) -> Result<(), String> {
    let mut old = serde_json::to_value(desktop_get_settings(app.state())).unwrap();
    let patch = settings.as_object().ok_or("Expected settings object")?;
    old.as_object_mut().unwrap().extend(patch.clone());
    let updated: Settings = serde_json::from_value(old).map_err(|e| e.to_string())?;
    if updated.server_url != desktop_get_settings(app.state()).server_url {
        return Err("Use desktop_set_server_url".into());
    }
    change(&app, |s| *s = updated)
}

#[tauri::command]
pub fn desktop_sync_bots(state: State<Desktop>, mut bots: Vec<Bot>) -> Result<(), String> {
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
pub fn desktop_set_widget_expression(state: State<Desktop>, expression: Expression) {
    state.widget.lock().unwrap().expression = expression;
}

#[tauri::command]
pub fn desktop_set_widget_capture_mode(app: AppHandle, mode: CaptureMode) {
    app.state::<Desktop>().widget.lock().unwrap().capture_mode = mode;
    avatar::visibility(&app);
}

#[tauri::command]
pub fn desktop_set_server_url(
    app: AppHandle,
    window: WebviewWindow,
    url: String,
) -> Result<(), String> {
    let target = config::server(&url)?;
    let state = app.state::<Desktop>();
    if window.label() != "server" && target.origin() != *state.origin.read().unwrap() {
        return Err("Switch origins from the desktop tray".into());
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
pub fn desktop_open_devtools(app: AppHandle) {
    if let Some(w) = app.get_webview_window("main") {
        tray::focus(&app);
        w.open_devtools();
    }
}

#[tauri::command]
pub async fn widget_action(
    app: AppHandle,
    action: String,
    id: Option<String>,
) -> Result<Value, String> {
    let state = app.state::<Desktop>();
    if action == "list" {
        let settings = desktop_get_settings(app.state());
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
        "pac" => trigger(&app, "desktop-pac"),
        "voice" => trigger(&app, "desktop-voice"),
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
