#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

use std::env;
use tauri::{WebviewUrl, WebviewWindowBuilder};

const DEFAULT_LYONBOT_URL: &str = "https://king-ly-u-1.tailcb461f.ts.net:8443/";

fn main() {
    tauri::Builder::default()
        .setup(|app| {
            let target = env::var("LYONBOT_URL")
                .ok()
                .map(|s| s.trim().to_string())
                .filter(|s| s.starts_with("http://") || s.starts_with("https://"))
                .unwrap_or_else(|| DEFAULT_LYONBOT_URL.to_string());

            let url = target
                .parse()
                .unwrap_or_else(|_| DEFAULT_LYONBOT_URL.parse().expect("valid default URL"));

            WebviewWindowBuilder::new(app, "main", WebviewUrl::External(url))
                .title("LyonBot")
                .inner_size(1280.0, 840.0)
                .min_inner_size(920.0, 620.0)
                .resizable(true)
                .build()?;
            Ok(())
        })
        .run(tauri::generate_context!())
        .expect("error while running LyonBot desktop application");
}
