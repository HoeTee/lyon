use tauri::AppHandle;
use tauri_plugin_updater::UpdaterExt;

pub fn configured(app: &AppHandle) -> bool {
    let Some(config) = app.config().plugins.0.get("updater") else {
        return false;
    };
    !config["pubkey"]
        .as_str()
        .unwrap_or_default()
        .trim()
        .is_empty()
        && config["endpoints"]
            .as_array()
            .is_some_and(|a| !a.is_empty())
}

#[tauri::command]
pub async fn desktop_check_update(app: AppHandle) -> Result<Option<String>, String> {
    if !configured(&app) {
        return Ok(None);
    }
    let updater = app.updater().map_err(|e| e.to_string())?;
    updater
        .check()
        .await
        .map(|u| u.map(|u| u.version))
        .map_err(|e| e.to_string())
}
