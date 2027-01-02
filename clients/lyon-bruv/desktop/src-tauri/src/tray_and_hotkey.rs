use crate::{
    bridge_commands::{self, Desktop},
    config::Settings,
};
use tauri::{
    menu::{Menu, MenuItem},
    tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent},
    AppHandle, Manager, WebviewUrl, WebviewWindowBuilder,
};
use tauri_plugin_autostart::ManagerExt;
use tauri_plugin_global_shortcut::GlobalShortcutExt;

pub fn focus(app: &AppHandle) {
    if let Some(w) = app.get_webview_window("main") {
        let _ = w.show();
        let _ = w.unminimize();
        let _ = w.set_focus();
    }
}

pub fn sync(app: &AppHandle, s: &Settings) -> Result<(), String> {
    let login = app.autolaunch();
    if login.is_enabled().map_err(|e| e.to_string())? != s.open_at_login {
        (if s.open_at_login {
            login.enable()
        } else {
            login.disable()
        })
        .map_err(|e| e.to_string())?;
    }
    let keys = app.global_shortcut();
    keys.unregister_all().map_err(|e| e.to_string())?;
    if s.keyboard_shortcut_enabled {
        keys.register(s.shortcut_keys.as_str())
            .map_err(|e| e.to_string())?;
    }
    Ok(())
}

fn server_dialog(app: &AppHandle) {
    if let Some(w) = app.get_webview_window("server") {
        let _ = w.set_focus();
        return;
    }
    let _ = WebviewWindowBuilder::new(app, "server", WebviewUrl::App("server.html".into()))
        .title("Switch Server URL")
        .inner_size(510., 200.)
        .center()
        .build();
}

pub fn install(app: &AppHandle) -> tauri::Result<()> {
    let settings = app.state::<Desktop>().settings.lock().unwrap().clone();
    if sync(app, &settings).is_err() {
        eprintln!("Desktop login or shortcut registration unavailable");
    }
    let menu = Menu::new(app)?;
    for (id, name) in [
        ("open", "Open LyonBot"),
        ("pac", "Point and Chat"),
        ("toggle", "Toggle Desktop Bot"),
        ("server", "Switch Server URL"),
        ("devtools", "Open DevTools"),
        ("quit", "Quit"),
    ] {
        let label = if id == "pac" {
            format!("{name} ({})", settings.shortcut_keys)
        } else {
            name.into()
        };
        menu.append(&MenuItem::with_id(app, id, label, true, None::<&str>)?)?;
    }
    TrayIconBuilder::new()
        .icon(app.default_window_icon().expect("bundled app icon").clone())
        .menu(&menu)
        .show_menu_on_left_click(false)
        .on_tray_icon_event(|tray, event| {
            if matches!(
                event,
                TrayIconEvent::Click {
                    button: MouseButton::Left,
                    button_state: MouseButtonState::Up,
                    ..
                }
            ) {
                focus(tray.app_handle())
            }
        })
        .on_menu_event(|app, event| match event.id.as_ref() {
            "open" => focus(app),
            "pac" => {
                let _ = crate::capture::overlay::launch(app, false);
            }
            "toggle" => {
                let _ = bridge_commands::change(app, |s| s.show_on_desktop = !s.show_on_desktop);
            }
            "server" => server_dialog(app),
            "devtools" => bridge_commands::open_devtools(app),
            "quit" => app.exit(0),
            _ => (),
        })
        .build(app)?;
    Ok(())
}
