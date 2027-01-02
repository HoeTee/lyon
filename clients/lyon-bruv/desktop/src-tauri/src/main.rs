#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod bridge_commands;
mod capture;
mod config;
mod floating_avatar;
mod tray_and_hotkey;
mod updater;

use bridge_commands::*;
use std::sync::{Arc, RwLock};
use tauri::{Manager, WebviewUrl, WebviewWindowBuilder};
use tauri_plugin_global_shortcut::ShortcutState;

fn main() {
    tauri::Builder::default()
        .plugin(tauri_plugin_single_instance::init(|app, _, _| {
            tray_and_hotkey::focus(app)
        }))
        .plugin(tauri_plugin_autostart::Builder::new().build())
        .plugin(
            tauri_plugin_global_shortcut::Builder::new()
                .with_handler(|app, _, event| {
                    if event.state() == ShortcutState::Pressed {
                        let _ = capture::overlay::launch(app, false);
                    }
                })
                .build(),
        )
        .invoke_handler(tauri::generate_handler![
            begin_point_pick,
            cancel_point_pick,
            capture::overlay::point_input,
            desktop_get_info,
            desktop_get_settings,
            desktop_update_settings,
            desktop_sync_bots,
            desktop_set_widget_expression,
            desktop_set_widget_capture_mode,
            desktop_set_server_url,
            desktop_open_devtools,
            updater::desktop_check_update,
            floating_avatar::widget_frame,
            widget_action
        ])
        .setup(|app| {
            if updater::configured(app.handle()) {
                app.handle()
                    .plugin(tauri_plugin_updater::Builder::new().build())?;
            }
            let mut settings =
                config::Settings::load(&app.path().app_config_dir()?).unwrap_or_default();
            if let Some(url) = std::env::var("LYONBOT_URL")
                .ok()
                .and_then(|v| config::server(&v).ok())
            {
                settings.server_url = url.into();
            }
            let url = config::server(&settings.server_url)?;
            let origin = Arc::new(RwLock::new(url.origin()));
            allow_server(app.handle(), &url)?;
            app.manage(Desktop {
                widget: floating_avatar::WidgetState::new(&settings).into(),
                settings: settings.into(),
                origin: origin.clone(),
            });
            WebviewWindowBuilder::new(app, "main", WebviewUrl::External(url))
                .on_navigation(move |url| url.origin() == *origin.read().unwrap())
                .title("LyonBot")
                .inner_size(1280., 840.)
                .min_inner_size(920., 620.)
                .build()?;
            capture::overlay::create(app.handle())?;
            floating_avatar::create(app.handle())?;
            tray_and_hotkey::install(app.handle())?;
            Ok(())
        })
        .on_window_event(|w, event| {
            if w.label() != "server" {
                if let tauri::WindowEvent::CloseRequested { api, .. } = event {
                    api.prevent_close();
                    if w.label() == "spotlight" {
                        capture::overlay::cancel(w.app_handle(), None)
                    } else {
                        let _ = w.hide();
                    }
                }
            }
        })
        .run(tauri::generate_context!())
        .expect("error while running LyonBot desktop application");
}
