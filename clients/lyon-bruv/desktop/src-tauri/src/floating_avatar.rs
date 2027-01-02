use crate::{bridge_commands::Desktop, config::Settings};
use serde::{Deserialize, Serialize};
use tauri::{
    AppHandle, Manager, PhysicalPosition, WebviewUrl, WebviewWindow, WebviewWindowBuilder,
};

type Point = (f64, f64);

#[derive(Clone, Copy, Default, Deserialize, Serialize, PartialEq, Debug)]
pub enum Expression {
    #[default]
    Normal,
    Idle,
    ThinkingDots,
    VoiceHappy,
}

#[derive(Clone, Copy, Default, Deserialize, PartialEq)]
pub enum CaptureMode {
    #[default]
    None,
    MainWindowSelection,
    DesktopPointAndChat,
    DesktopVoice,
}

#[derive(Clone, Serialize, Deserialize)]
pub struct Bot {
    pub id: String,
    pub name: String,
    #[serde(default)]
    pub color: String,
    #[serde(default)]
    pub shape: String,
    #[serde(default)]
    pub eyes: String,
    #[serde(default)]
    pub size: Option<Point>,
}

impl Bot {
    pub fn desktop() -> Self {
        Self {
            id: "desktop".into(),
            name: "Desktop".into(),
            color: "#E06F2F".into(),
            shape: "capsule".into(),
            eyes: "pill".into(),
            size: None,
        }
    }
    fn dimensions(&self) -> Point {
        let (w, h) = self.size.unwrap_or(if self.shape == "star" {
            (54., 54.)
        } else {
            (60., 40.)
        });
        (w.clamp(24., 66.), h.clamp(20., 66.))
    }
}

pub struct WidgetState {
    pub enabled: bool,
    pub bound_bot_id: Option<String>,
    pub capture_mode: CaptureMode,
    pub expression: Expression,
    pub bots: Vec<Bot>,
    center: Option<Point>,
    drag_offset: Option<Point>,
    last_origin: Option<Point>,
    ignoring: bool,
}

impl WidgetState {
    pub fn new(s: &Settings) -> Self {
        Self {
            enabled: s.show_on_desktop,
            bound_bot_id: s.widget_bound_bot_id.clone(),
            capture_mode: CaptureMode::None,
            expression: Expression::Normal,
            bots: vec![Bot::desktop()],
            center: s.widget_center,
            drag_offset: None,
            last_origin: None,
            ignoring: false,
        }
    }
    pub fn should_show_widget(&self) -> bool {
        self.enabled
            && matches!(
                self.capture_mode,
                CaptureMode::None | CaptureMode::MainWindowSelection
            )
    }
    pub fn bot(&self) -> &Bot {
        self.bots
            .iter()
            .find(|b| Some(&b.id) == self.bound_bot_id.as_ref())
            .unwrap_or(&self.bots[0])
    }
    pub fn apply(&mut self, s: &Settings) {
        self.enabled = s.show_on_desktop;
        self.bound_bot_id = s.widget_bound_bot_id.clone();
        if self.drag_offset.is_none() {
            self.center = s.widget_center;
        }
    }
}

struct WorkArea {
    start: Point,
    end: Point,
    dpi: f64,
}
impl WorkArea {
    fn clamp(&self, (x, y): Point, (w, h): Point) -> Point {
        let axis = |v: f64, a: f64, b: f64, size: f64| {
            let margin = (size * self.dpi / 2.).min((b - a) / 2.);
            v.clamp(a + margin, b - margin)
        };
        (
            axis(x, self.start.0, self.end.0, w),
            axis(y, self.start.1, self.end.1, h),
        )
    }
    fn placement(&self, center: Point) -> (Point, Point) {
        let anchor = (
            if center.0 > (self.start.0 + self.end.0) / 2. {
                402.
            } else {
                40.
            },
            88.,
        );
        (
            anchor,
            (
                center.0 - anchor.0 * self.dpi,
                center.1 - anchor.1 * self.dpi,
            ),
        )
    }
    fn initial(&self) -> Point {
        (self.end.0 - 80. * self.dpi, self.end.1 - 80. * self.dpi)
    }
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct Motion {
    gaze_x: f64,
    gaze_y: f64,
    scale: f64,
    tilt: f64,
}
fn motion((x, y): Point) -> Motion {
    let distance = x.hypot(y);
    let radius = distance.max(50.);
    Motion {
        gaze_x: x / radius,
        gaze_y: y / radius,
        scale: (1.20 - distance / 1600.).clamp(0.82, 1.20),
        tilt: 47. * x / radius,
    }
}

fn workspace(app: &AppHandle, at: Option<Point>) -> Result<WorkArea, String> {
    let monitor = at
        .and_then(|(x, y)| app.monitor_from_point(x, y).ok().flatten())
        .or_else(|| app.primary_monitor().ok().flatten())
        .ok_or("No display")?;
    let r = monitor.work_area();
    let (x, y) = (r.position.x as f64, r.position.y as f64);
    Ok(WorkArea {
        start: (x, y),
        end: (x + r.size.width as f64, y + r.size.height as f64),
        dpi: monitor.scale_factor(),
    })
}

#[cfg(target_os = "windows")]
pub(crate) fn exclude_from_capture(w: &WebviewWindow) -> tauri::Result<()> {
    use windows::Win32::UI::WindowsAndMessaging::{
        GetWindowDisplayAffinity, SetWindowDisplayAffinity, WDA_EXCLUDEFROMCAPTURE,
    };
    let hwnd = w.hwnd()?;
    // The window belongs to this process and is alive for the duration of the call.
    unsafe { SetWindowDisplayAffinity(hwnd, WDA_EXCLUDEFROMCAPTURE) }
        .map_err(std::io::Error::other)?;
    let mut affinity = 0;
    unsafe { GetWindowDisplayAffinity(hwnd, &mut affinity) }.map_err(std::io::Error::other)?;
    if affinity != WDA_EXCLUDEFROMCAPTURE.0 {
        return Err(std::io::Error::other("Display capture exclusion unavailable").into());
    }
    Ok(())
}
#[cfg(not(target_os = "windows"))]
pub(crate) fn exclude_from_capture(_: &WebviewWindow) -> tauri::Result<()> {
    Ok(())
}

pub fn create(app: &AppHandle) -> tauri::Result<()> {
    for (label, width, height) in [("widget", 442., 176.), ("widget-menu", 300., 502.)] {
        let w =
            WebviewWindowBuilder::new(app, label, WebviewUrl::App(format!("{label}.html").into()))
                .title("LyonBot")
                .transparent(true)
                .decorations(false)
                .shadow(false)
                .always_on_top(true)
                .skip_taskbar(true)
                .resizable(label == "widget-menu")
                .min_inner_size(width, if label == "widget" { height } else { 1. })
                .visible(false)
                .focused(false)
                .focusable(label != "widget")
                .inner_size(width, height)
                .build()?;
        let _ = exclude_from_capture(&w);
        if label == "widget-menu" {
            let menu = w.clone();
            w.on_window_event(move |event| {
                if matches!(event, tauri::WindowEvent::Focused(false)) {
                    let _ = menu.hide();
                }
            });
        }
    }
    visibility(app);
    Ok(())
}

pub fn visibility(app: &AppHandle) {
    let show = app
        .state::<Desktop>()
        .widget
        .lock()
        .unwrap()
        .should_show_widget();
    if let Some(w) = app.get_webview_window("widget") {
        if show {
            let _ = w.show();
        } else {
            let _ = w.hide();
            if let Some(m) = app.get_webview_window("widget-menu") {
                let _ = m.hide();
            }
        }
    }
}

fn position((x, y): Point) -> PhysicalPosition<i32> {
    PhysicalPosition::new(x.round() as i32, y.round() as i32)
}
fn cursor(app: &AppHandle) -> Result<Point, String> {
    app.cursor_position()
        .map(|p| (p.x, p.y))
        .map_err(|e| e.to_string())
}

#[derive(Serialize)]
pub struct Frame {
    anchor: Point,
    clearance: Point,
    bot: Bot,
    size: Point,
    expression: Expression,
    #[serde(flatten)]
    motion: Motion,
}

#[tauri::command]
pub async fn widget_frame(app: AppHandle, window: WebviewWindow) -> Result<Option<Frame>, String> {
    let state = app.state::<Desktop>();
    let (mut center, drag) = {
        let s = state.widget.lock().unwrap();
        if !s.should_show_widget() {
            return Ok(None);
        }
        (s.center, s.drag_offset)
    };
    let (x, y) = cursor(&app)?;
    if let Some((dx, dy)) = drag {
        center = Some((x - dx, y - dy));
    }
    let area = workspace(&app, center)?;
    let mut s = state.widget.lock().unwrap();
    let bot = s.bot().clone();
    let size = bot.dimensions();
    let center = area.clamp(center.unwrap_or_else(|| area.initial()), size);
    let (anchor, origin) = area.placement(center);
    let delta = ((x - center.0) / area.dpi, (y - center.1) / area.dpi);
    let ignore =
        drag.is_none() && (delta.0.abs() > size.0 / 2. + 5. || delta.1.abs() > size.1 / 2. + 5.);
    let move_window = s.last_origin != Some(origin);
    let change_ignore = s.ignoring != ignore;
    s.center = Some(center);
    s.last_origin = Some(origin);
    s.ignoring = ignore;
    let expression = s.expression;
    drop(s);
    if move_window {
        window
            .set_position(position(origin))
            .map_err(|e| e.to_string())?;
    }
    if change_ignore {
        window
            .set_ignore_cursor_events(ignore)
            .map_err(|e| e.to_string())?;
    }
    Ok(Some(Frame {
        anchor,
        clearance: (
            ((center.0 - area.start.0).min(area.end.0 - center.0) / area.dpi).min(40.),
            (center.1 - area.start.1).min(area.end.1 - center.1) / area.dpi,
        ),
        bot,
        size,
        expression,
        motion: motion(delta),
    }))
}

pub fn drag(app: &AppHandle, start: bool) -> Result<Option<Point>, String> {
    let (x, y) = cursor(app)?;
    let state = app.state::<Desktop>();
    let mut s = state.widget.lock().unwrap();
    if start {
        s.drag_offset = s.center.map(|(cx, cy)| (x - cx, y - cy));
        Ok(None)
    } else {
        s.drag_offset = None;
        Ok(s.center)
    }
}

pub fn show_menu(app: &AppHandle) -> Result<(), String> {
    let menu = app
        .get_webview_window("widget-menu")
        .ok_or("Menu unavailable")?;
    let p = cursor(app)?;
    let area = workspace(app, Some(p))?;
    let count = app
        .state::<Desktop>()
        .widget
        .lock()
        .unwrap()
        .bots
        .len()
        .min(10);
    let h = (192. + 31. * count as f64).min((area.end.1 - area.start.1) / area.dpi);
    let (w2, h2) = (150. * area.dpi, h * area.dpi / 2.);
    let (x, y) = area.clamp((p.0 - w2, p.1 + h2), (300., h));
    menu.set_size(tauri::LogicalSize::new(300., h))
        .and_then(|_| menu.set_position(position((x - w2, y - h2))))
        .and_then(|_| menu.show())
        .and_then(|_| menu.set_focus())
        .map_err(|e| e.to_string())
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn anchor_flip_preserves_center() {
        let a = WorkArea {
            start: (0., 0.),
            end: (2560., 1600.),
            dpi: 1.5,
        };
        for (x, expected) in [(1280., 40.), (1281., 402.)] {
            let (anchor, origin) = a.placement((x, 500.));
            assert_eq!(anchor, (expected, 88.));
            assert_eq!(
                (origin.0 + anchor.0 * a.dpi, origin.1 + anchor.1 * a.dpi),
                (x, 500.)
            );
        }
    }
    #[test]
    fn bounds_use_body_and_work_area_without_snap() {
        let a = WorkArea {
            start: (-1920., 40.),
            end: (-64., 1040.),
            dpi: 1.5,
        };
        assert_eq!(a.initial(), (-184., 920.));
        assert_eq!(a.clamp((0., 1100.), (60., 40.)), (-109., 1010.));
        assert_eq!(a.clamp((-2000., 0.), (40., 60.)), (-1890., 85.));
        assert_eq!(a.clamp((-110., 1009.), (60., 40.)), (-110., 1009.));
        let mut bot = Bot::desktop();
        assert_eq!(bot.dimensions(), (60., 40.));
        bot.shape = "star".into();
        assert_eq!(bot.dimensions(), (54., 54.));
        bot.size = Some((120., 2.));
        assert_eq!(bot.dimensions(), (66., 20.));
    }
    #[test]
    fn gaze_limits() {
        let m = motion((0., 0.));
        assert_eq!((m.scale, m.tilt, m.gaze_y), (1.2, 0., 0.));
        for x in [-3000., 3000.] {
            let m = motion((x, 0.));
            assert_eq!((m.scale, m.tilt.abs(), m.gaze_x.abs()), (0.82, 47., 1.));
        }
        let m = motion((30., 40.));
        assert_eq!((m.gaze_x, m.gaze_y), (0.6, 0.8));
    }
    #[test]
    fn visibility_and_binding_are_independent() {
        use CaptureMode::*;
        let mut s = WidgetState::new(&Settings::default());
        let mut mint = Bot::desktop();
        mint.id = "mint".into();
        s.bots.push(mint);
        assert_eq!(s.bot().id, "desktop");
        for enabled in [true, false] {
            s.apply(&Settings {
                show_on_desktop: enabled,
                widget_bound_bot_id: Some("mint".into()),
                ..Settings::default()
            });
            for (mode, visible) in [
                (None, true),
                (MainWindowSelection, true),
                (DesktopPointAndChat, false),
                (DesktopVoice, false),
            ] {
                s.capture_mode = mode;
                assert_eq!(s.should_show_widget(), enabled && visible);
                assert_eq!(s.bot().id, "mint");
            }
        }
    }
}
