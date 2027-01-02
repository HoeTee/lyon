use super::*;
use crate::{
    bridge_commands::{self, Desktop},
    floating_avatar::{self as avatar, CaptureMode},
    tray_and_hotkey,
};
use serde_json::{json, Value};
use std::sync::Mutex;
use tauri::{
    AppHandle, Emitter, Manager, PhysicalPosition, PhysicalSize, WebviewUrl, WebviewWindow,
    WebviewWindowBuilder,
};

#[derive(Default)]
pub struct Picker(Mutex<Live>);
#[derive(Default)]
struct Live {
    session: Session,
    request: Option<BeginPointPick>,
    desktop: PhysicalRect,
    monitors: Vec<(PhysicalRect, f64)>,
    generation: u64,
    capture_seq: u64,
    mini: bool,
}
impl Live {
    fn cancel_generation(&self, request_id: Option<&str>) -> Option<u64> {
        let active = self.request.as_ref()?.request_id.as_deref();
        match (request_id, active) {
            (Some(id), Some(active_id)) if id != active_id => None,
            _ => Some(self.generation),
        }
    }
    fn selection(
        &mut self,
        request: &BeginPointPick,
        png_base64: String,
        context: PointContext,
    ) -> PointSelection {
        self.capture_seq += 1;
        PointSelection {
            selection_id: format!("sel-{}-{}", self.generation, self.capture_seq),
            entry: request.entry,
            request_id: request.request_id.clone(),
            bot_id: request.bot_id.clone(),
            png_base64,
            context,
        }
    }
    fn restart(&mut self) {
        self.session.restore();
        self.session.finish();
        self.session.arm();
        self.session.ready();
    }
    fn switch_voice(&mut self, voice: bool) {
        if let Some(req) = &mut self.request {
            req.entry = if voice {
                PointEntry::Voice
            } else {
                PointEntry::Spotlight
            };
            self.generation += 1;
            self.restart();
        }
    }
    fn monitor(&self, p: Pixel) -> (PhysicalRect, f64) {
        self.monitors
            .iter()
            .copied()
            .find(|(r, _)| r.contains(p))
            .unwrap_or((self.desktop, 1.))
    }
}
pub fn create(app: &AppHandle) -> tauri::Result<()> {
    app.manage(Picker::default());
    WebviewWindowBuilder::new(app, "spotlight", WebviewUrl::App("spotlight.html".into()))
        .title("Point and Chat")
        .transparent(true)
        .decorations(false)
        .shadow(false)
        .always_on_top(true)
        .skip_taskbar(true)
        .visible(false)
        .focused(false)
        .build()?;
    Ok(())
}
fn mode(app: &AppHandle, value: CaptureMode) {
    app.state::<Desktop>().widget.lock().unwrap().capture_mode = value;
    avatar::visibility(app)
}
fn surface(app: &AppHandle) -> Result<WebviewWindow, String> {
    app.get_webview_window("spotlight")
        .ok_or_else(|| "Missing picker".into())
}
fn err(e: tauri::Error) -> String {
    e.to_string()
}
fn exclude_surfaces(app: &AppHandle) -> Result<(), String> {
    for label in ["widget", "widget-menu", "spotlight"] {
        avatar::exclude_from_capture(&app.get_webview_window(label).ok_or("Missing surface")?)
            .map_err(err)?;
    }
    Ok(())
}
pub fn launch(app: &AppHandle, voice: bool) -> Result<(), String> {
    let state = app.state::<Desktop>();
    let voice = voice || state.settings.lock().unwrap().auto_voice_on_pac;
    let bot_id = Some(state.widget.lock().unwrap().bot().id.clone());
    begin(
        app,
        BeginPointPick {
            entry: if voice {
                PointEntry::Voice
            } else {
                PointEntry::Spotlight
            },
            bot_id,
            request_id: None,
        },
        true,
    )
}
pub fn begin(app: &AppHandle, mut request: BeginPointPick, mini: bool) -> Result<(), String> {
    if !cfg!(windows) {
        return Err("Point and Chat requires Windows".into());
    }
    let w = surface(app)?;
    let main = app.get_webview_window("main").ok_or("Missing main")?;
    let entry = request.entry;
    let mini = mini || entry == PointEntry::Spotlight;
    let monitors: Vec<_> = app
        .available_monitors()
        .map_err(err)?
        .into_iter()
        .map(|m| {
            let p = m.position();
            let s = m.size();
            (
                PhysicalRect {
                    x: p.x,
                    y: p.y,
                    w: s.width as i32,
                    h: s.height as i32,
                },
                m.scale_factor(),
            )
        })
        .collect();
    let d = monitors
        .iter()
        .map(|m| m.0)
        .reduce(|a, b| {
            PhysicalRect::between(
                (a.x.min(b.x), a.y.min(b.y)),
                (a.right().max(b.right()), a.bottom().max(b.bottom())),
            )
        })
        .ok_or("No display")?;
    exclude_surfaces(app)?;
    let state = app.state::<Desktop>();
    let widget = state.widget.lock().unwrap();
    if request.bot_id.is_none() {
        request.bot_id = Some(widget.bot().id.clone())
    }
    drop(widget);
    let picker = app.state::<Picker>();
    let generation = {
        let mut live = picker.0.lock().unwrap();
        if !live.session.arm() {
            return Err("Picker already active".into());
        }
        live.desktop = d;
        live.monitors = monitors;
        live.request = Some(request);
        live.generation += 1;
        live.mini = mini;
        live.generation
    };
    let result = (|| {
        if entry == PointEntry::Composer {
            main.minimize()?;
        }
        mode(
            app,
            match entry {
                PointEntry::Composer => CaptureMode::MainWindowSelection,
                PointEntry::Voice if mini => CaptureMode::DesktopVoice,
                PointEntry::Voice => CaptureMode::MainWindowSelection,
                PointEntry::Spotlight => CaptureMode::DesktopPointAndChat,
            },
        );
        w.set_position(PhysicalPosition::new(d.x, d.y))?;
        w.set_size(PhysicalSize::new(d.w as u32, d.h as u32))?;
        w.show()?;
        w.set_focus()?;
        let mut live = picker.0.lock().unwrap();
        if live.generation != generation || live.request.is_none() {
            let hide = live.request.is_none();
            drop(live);
            if hide {
                w.hide()?;
            }
            return Ok(false);
        }
        live.session.ready();
        drop(live);
        w.emit_to("spotlight", "point://start", ())?;
        Ok::<_, tauri::Error>(true)
    })();
    match result {
        Err(e) => {
            finish(app, generation, Outcome::Cancelled);
            return Err(e.to_string());
        }
        Ok(false) => return Ok(()),
        Ok(true) => (),
    }
    if mini && entry == PointEntry::Voice {
        bridge_commands::trigger(app, "desktop-voice")
    } else if mini {
        bridge_commands::trigger(app, "desktop-pac")
    }
    Ok(())
}
pub fn active(app: &AppHandle) -> bool {
    app.state::<Picker>().0.lock().unwrap().session.phase != Phase::Idle
}
// Also handle a call ending in the main webview (remote hangup or disconnect).
pub fn sync_mode(app: &AppHandle, requested: CaptureMode) -> Result<(), String> {
    let picker = app.state::<Picker>();
    let mut live = picker.0.lock().unwrap();
    if live.session.phase == Phase::Idle {
        drop(live);
        mode(app, requested);
    } else if live.mini
        && requested == CaptureMode::DesktopPointAndChat
        && live
            .request
            .as_ref()
            .is_some_and(|r| r.entry == PointEntry::Voice)
    {
        live.switch_voice(false);
        drop(live);
        mode(app, requested);
        surface(app)?
            .emit_to("spotlight", "point://start", ())
            .map_err(err)?;
    } else if live.mini && requested == CaptureMode::None {
        let generation = live.generation;
        drop(live);
        finish(app, generation, Outcome::Cancelled);
    }
    Ok(())
}
pub fn cancel(app: &AppHandle, request_id: Option<&str>) {
    let picker = app.state::<Picker>();
    let generation = picker.0.lock().unwrap().cancel_generation(request_id);
    if let Some(generation) = generation {
        finish(app, generation, Outcome::Cancelled);
    }
}
enum Outcome {
    Completed(String, PointContext),
    Failed(String),
    Cancelled,
}
fn finish(app: &AppHandle, generation: u64, outcome: Outcome) {
    let picker = app.state::<Picker>();
    let mut live = picker.0.lock().unwrap();
    if live.generation != generation {
        return;
    }
    let Some(request) = live.request.take() else {
        return;
    };
    let widget_voice = live.mini && request.entry == PointEntry::Voice;
    let result = match outcome {
        Outcome::Completed(png, context) => {
            let selection = live.selection(&request, png, context);
            // A widget call outlives each visual turn. Keep the pill until hangup.
            if widget_voice {
                live.request = Some(request);
                live.restart();
                drop(live);
                let _ = app.emit_to("main", "point://completed", selection);
                return;
            }
            Ok(selection)
        }
        Outcome::Failed(error) => Err((
            "point://failed",
            json!({"requestId":request.request_id,"error":error}),
        )),
        Outcome::Cancelled => Err((
            "point://cancelled",
            json!({"requestId":request.request_id,"entry":request.entry}),
        )),
    };
    live.session.restore();
    drop(live);
    if let Ok(w) = surface(app) {
        let _ = w.hide();
    }
    if request.entry == PointEntry::Composer {
        tray_and_hotkey::focus(app)
    }
    mode(app, CaptureMode::None);
    match result {
        Ok(selection) => {
            let _ = app.emit_to("main", "point://completed", selection);
        }
        Err((event, payload)) => {
            if widget_voice {
                let _ = app.emit_to("main", "desktop-hangup", json!({"botId":request.bot_id}));
            }
            let _ = app.emit_to("main", event, payload);
        }
    }
    picker.0.lock().unwrap().session.finish();
}
#[tauri::command]
pub async fn point_input(
    window: WebviewWindow,
    app: AppHandle,
    action: String,
    generation: Option<u64>,
    position: Option<Pixel>,
    text: Option<String>,
) -> Result<Value, String> {
    bridge_commands::authorize(&window)?;
    if window.label() != "spotlight" {
        return Err("Local picker only".into());
    }
    tauri::async_runtime::spawn_blocking(move || input(app, action, generation, position, text))
        .await
        .map_err(|_| "Picker worker failed")?
}
fn input(
    app: AppHandle,
    action: String,
    generation: Option<u64>,
    position: Option<Pixel>,
    text: Option<String>,
) -> Result<Value, String> {
    let picker = app.state::<Picker>();
    let mut live = picker.0.lock().unwrap();
    let gen = live.generation;
    let Some(req) = live.request.as_ref() else {
        return Ok(Value::Null);
    };
    if action == "state" {
        let entry = req.entry;
        let mini = live.mini;
        let bot = req.bot_id.clone();
        let d = live.desktop;
        let monitors = live.monitors.clone();
        drop(live);
        let state = app.state::<Desktop>();
        let cursor = app.cursor_position().map_err(err)?;
        let keys = state.settings.lock().unwrap().shortcut_keys.clone();
        let widget = state.widget.lock().unwrap();
        return Ok(json!({
            "entry":entry,"mini":mini,"generation":gen,"bot":bot,"bots":widget.bots,"keys":keys,
            "cursor":[cursor.x-d.x as f64,cursor.y-d.y as f64],
            "monitors":monitors.iter().map(|(r,s)|json!([r.x-d.x,r.y-d.y,r.w,r.h,s])).collect::<Vec<_>>()
        }));
    }
    if generation != Some(gen) {
        return Ok(Value::Null);
    }
    if action == "dismiss" || action == "settings" {
        drop(live);
        finish(&app, gen, Outcome::Cancelled);
        if action == "settings" {
            tray_and_hotkey::focus(&app);
            bridge_commands::trigger(&app, "desktop-settings")
        }
        return Ok(Value::Null);
    }
    if live.mini && matches!(action.as_str(), "hangup" | "voice" | "send" | "bot") {
        if !matches!(live.session.phase, Phase::Hovering | Phase::Committing) {
            return Ok(Value::Null);
        }
        let live_phase_committing = live.session.phase == Phase::Committing;
        let req = live.request.as_mut().unwrap();
        let bot = req.bot_id.clone();
        if action == "send" {
            let message = text
                .filter(|t| !t.trim().is_empty() && t.len() <= 16384)
                .ok_or("Invalid message")?;
            drop(live);
            app.emit_to(
                "main",
                "desktop-message",
                json!({"botId":bot,"text":message}),
            )
            .map_err(err)?;
            finish(&app, gen, Outcome::Cancelled);
            return Ok(Value::Null);
        }
        if action == "bot" {
            if live_phase_committing {
                return Err("Selection in progress".into());
            }
            if req.entry == PointEntry::Voice {
                return Err("Hang up first".into());
            }
            let id = text.ok_or("Missing bot")?;
            if !app
                .state::<Desktop>()
                .widget
                .lock()
                .unwrap()
                .bots
                .iter()
                .any(|b| b.id == id)
            {
                return Err("Unknown bot".into());
            }
            req.bot_id = Some(id);
            live.session.snap = None;
            live.session.seq.next();
            return Ok(Value::Null);
        }
        let voice = action == "voice";
        live.switch_voice(voice);
        drop(live);
        mode(
            &app,
            if voice {
                CaptureMode::DesktopVoice
            } else {
                CaptureMode::DesktopPointAndChat
            },
        );
        app.emit_to(
            "main",
            if voice {
                "desktop-voice"
            } else {
                "desktop-hangup"
            },
            json!({"botId":bot}),
        )
        .map_err(err)?;
        return Ok(json!(gen + 1));
    }
    let d = live.desktop;
    let (x, y) = position.ok_or("Missing position")?;
    let p = (d.x.saturating_add(x), d.y.saturating_add(y));
    let (screen, scale) = live.monitor(p);
    let candidate = match action.as_str() {
        "hover" if live.session.phase == Phase::Hovering => {
            let n = live.session.seq.next();
            drop(live);
            let c = win_probe::probe(p, screen);
            let mut live = picker.0.lock().unwrap();
            if !live.session.seq.current(n) {
                return Ok(Value::Null);
            }
            live.session.snap = c.clone();
            c
        }
        "press" => {
            live.session.press(p, scale);
            if live.session.phase == Phase::Pressed && live.session.snap.is_none() {
                let n = live.session.seq.next();
                drop(live);
                let c = win_probe::probe(p, screen);
                let mut live = picker.0.lock().unwrap();
                if live.session.seq.current(n) && live.session.phase == Phase::Pressed {
                    live.session.snap = c.clone();
                }
                c
            } else {
                live.session.snap.clone()
            }
        }
        "move" => live.session.motion(p),
        "release" => {
            let screens = live.monitors.iter().map(|m| m.0).collect::<Vec<_>>();
            let Some(c) = live.session.lock(p, d, &screens) else {
                return Ok(Value::Null);
            };
            drop(live);
            let result = (|| {
                exclude_surfaces(&app)?;
                let data = win_capture::pixels(c.rect)?;
                win_capture::encode(c.rect, &data)
            })();
            match result {
                Ok(bytes) => finish(
                    &app,
                    gen,
                    Outcome::Completed(bytes, c.into_context(win_probe::window_identity)),
                ),
                Err(e) => {
                    finish(&app, gen, Outcome::Failed(e.clone()));
                    return Err(e);
                }
            }
            return Ok(Value::Null);
        }
        _ => return Ok(Value::Null),
    };
    Ok(candidate.map(|c|json!({
        "rect":[c.rect.x-d.x,c.rect.y-d.y,c.rect.w,c.rect.h],
        "app":c.context.app_name,
        "name":if c.context.control_name.is_empty(){c.context.window_title}else{c.context.control_name}
    })).unwrap_or_default())
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn selection_ids_survive_voice_restarts_and_new_picks() {
        let mut live = Live {
            generation: 7,
            ..Default::default()
        };
        let mut request = BeginPointPick {
            entry: PointEntry::Voice,
            request_id: None,
            bot_id: None,
        };
        for seq in 1..=12 {
            let selection = live.selection(&request, String::new(), PointContext::default());
            let wire = json!(selection);
            assert_eq!(wire["selectionId"], format!("sel-7-{seq}"));
            assert!(wire["requestId"].is_null());
            live.restart();
            assert_eq!(json!(selection)["selectionId"], wire["selectionId"]);
        }
        live.generation += 1;
        request.entry = PointEntry::Composer;
        request.request_id = Some("next".into());
        let wire = json!(live.selection(&request, String::new(), PointContext::default()));
        assert_eq!(wire["selectionId"], "sel-8-13");
        assert_eq!(wire["requestId"], "next");
    }
    #[test]
    fn cancel_point_pick_ignores_only_conflicting_request_ids() {
        let mut live = Live {
            generation: 3,
            request: Some(BeginPointPick {
                entry: PointEntry::Composer,
                request_id: Some("active".into()),
                bot_id: None,
            }),
            ..Default::default()
        };
        assert_eq!(live.cancel_generation(Some("stale")), None);
        assert_eq!(live.cancel_generation(Some("active")), Some(3));
        assert_eq!(live.cancel_generation(None), Some(3));
        live.request.as_mut().unwrap().request_id = None;
        assert_eq!(live.cancel_generation(Some("any")), Some(3));
        assert_eq!(live.cancel_generation(None), Some(3));
        live.request = None;
        assert_eq!(live.cancel_generation(None), None);
    }
    #[test]
    fn hangup_invalidates_pending_capture_and_preserves_bot() {
        let mut live = Live {
            mini: true,
            request: Some(BeginPointPick {
                entry: PointEntry::Voice,
                request_id: None,
                bot_id: Some("mint".into()),
            }),
            ..Default::default()
        };
        live.session.arm();
        live.session.ready();
        let ticket = live.session.seq.next();
        let gen = live.generation;
        live.switch_voice(false);
        assert_eq!(live.session.phase, Phase::Hovering);
        assert!(!live.session.seq.current(ticket));
        assert_ne!(gen, live.generation);
        let request = live.request.unwrap();
        assert_eq!(request.entry, PointEntry::Spotlight);
        assert_eq!(request.bot_id.as_deref(), Some("mint"));
    }
}
