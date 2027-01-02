pub mod overlay;
mod resolver;
#[cfg(any(windows, test))]
mod visual_regions;
mod win_capture;
mod win_probe;

use resolver::Candidate;
use serde::{Deserialize, Serialize};

#[derive(Clone, Copy, Debug, Deserialize, Serialize, PartialEq)]
pub enum PointEntry {
    #[serde(alias = "composer")]
    Composer,
    #[serde(alias = "spotlight")]
    Spotlight,
    #[serde(alias = "voice")]
    Voice,
}
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct BeginPointPick {
    pub entry: PointEntry,
    pub request_id: Option<String>,
    pub bot_id: Option<String>,
}
#[derive(Clone, Serialize)]
#[serde(rename_all = "camelCase")]
struct PointSelection {
    entry: PointEntry,
    request_id: Option<String>,
    bot_id: Option<String>,
    png_base64: String,
    context: PointContext,
}
#[derive(Clone, Copy, Default, Serialize, Debug, PartialEq)]
#[serde(rename_all = "lowercase")]
enum SelectionMode {
    #[default]
    Snap,
    Rectangle,
}
#[derive(Clone, Default, Serialize, Debug)]
struct PointContext {
    selection_mode: SelectionMode,
    app_name: String,
    window_title: String,
    control_type: String,
    control_name: String,
    accessible_text: String,
}
fn clean(s: &str, max: usize) -> String {
    static PRIVATE: std::sync::LazyLock<regex::Regex> = std::sync::LazyLock::new(|| {
        regex::Regex::new(
            r"(?ix)
            [/\\:@] | www\.
            | \b(?:pid|hwnd)(?:\b|[0-9])
            | \b[xy]\s*=
            | [+-]?\d+\s*,\s*[+-]?\d+
        ",
        )
        .unwrap()
    });
    // Scan the complete normalized field before clipping, including joined PID1234.
    let text: String = s.chars().filter(|c| !c.is_control()).collect();
    // A control can also separate a label from a key ("Title\nPID=...").
    if PRIVATE.is_match(&text)
        || (text.len() != s.len() && PRIVATE.is_match(&s.replace(char::is_control, " ")))
    {
        return String::new();
    }
    text.trim().chars().take(max).collect()
}
impl PointContext {
    fn bounded(mut self) -> Self {
        self.app_name = clean(&self.app_name, 128);
        if self.app_name.is_empty() {
            self.app_name = "Desktop".into();
        }
        self.window_title = clean(&self.window_title, 256);
        self.control_name = clean(&self.control_name, 128);
        self.control_type = clean(&self.control_type, 64);
        self.accessible_text = clean(&self.accessible_text, 4096);
        self
    }
}
type Pixel = (i32, i32);
#[derive(Clone, Copy, Default, Debug, PartialEq, Eq, Serialize)]
struct PhysicalRect {
    x: i32,
    y: i32,
    w: i32,
    h: i32,
}
impl PhysicalRect {
    fn between((x, y): Pixel, (u, v): Pixel) -> Self {
        Self {
            x: x.min(u),
            y: y.min(v),
            w: x.abs_diff(u).min(i32::MAX as u32) as i32,
            h: y.abs_diff(v).min(i32::MAX as u32) as i32,
        }
    }
    fn right(self) -> i32 {
        self.x.saturating_add(self.w)
    }
    fn bottom(self) -> i32 {
        self.y.saturating_add(self.h)
    }
    fn contains(self, (x, y): Pixel) -> bool {
        x >= self.x && x < self.right() && y >= self.y && y < self.bottom()
    }
    fn clip(self, b: Self) -> Option<Self> {
        let x = self.x.max(b.x);
        let y = self.y.max(b.y);
        let w = self.right().min(b.right()).saturating_sub(x);
        let h = self.bottom().min(b.bottom()).saturating_sub(y);
        (w > 0 && h > 0).then_some(Self { x, y, w, h })
    }
    fn area(self) -> i64 {
        i64::from(self.w) * i64::from(self.h)
    }
}
#[derive(Default, Copy, Clone, PartialEq, Debug)]
enum Phase {
    #[default]
    Idle,
    Arming,
    Hovering,
    Pressed,
    Dragging,
    Committing,
    Restore,
}
#[derive(Default)]
struct Session {
    phase: Phase,
    seq: resolver::Sequence,
    anchor: Pixel,
    scale: f64,
    snap: Option<Candidate>,
}
impl Session {
    fn arm(&mut self) -> bool {
        if self.phase != Phase::Idle {
            return false;
        }
        self.phase = Phase::Arming;
        true
    }
    fn ready(&mut self) {
        if self.phase == Phase::Arming {
            self.phase = Phase::Hovering
        }
    }
    fn press(&mut self, p: Pixel, scale: f64) {
        if self.phase == Phase::Hovering {
            self.seq.next();
            self.anchor = p;
            self.scale = scale;
            self.phase = Phase::Pressed;
            if self.snap.as_ref().is_some_and(|c| !c.rect.contains(p)) {
                self.snap = None
            }
        }
    }
    fn motion(&mut self, p: Pixel) -> Option<Candidate> {
        if self.phase == Phase::Pressed
            && f64::from(p.0.abs_diff(self.anchor.0)).hypot(f64::from(p.1.abs_diff(self.anchor.1)))
                > 5. * self.scale
        {
            self.phase = Phase::Dragging;
            self.snap = None;
        }
        if self.phase == Phase::Dragging {
            return resolver::resolve(
                Some(PhysicalRect::between(self.anchor, p)),
                None,
                None,
                None,
            );
        }
        self.snap.clone()
    }
    fn lock(
        &mut self,
        p: Pixel,
        desktop: PhysicalRect,
        monitors: &[PhysicalRect],
    ) -> Option<Candidate> {
        if !matches!(self.phase, Phase::Pressed | Phase::Dragging) {
            return None;
        }
        let c = self.motion(p);
        self.phase = Phase::Hovering;
        let c = c?;
        if c.rect.clip(desktop) != Some(c.rect)
            || c.rect == desktop
            || monitors.iter().any(|m| m.clip(c.rect) == Some(*m))
        {
            return None;
        }
        self.phase = Phase::Committing;
        self.seq.next();
        Some(c)
    }
    fn restore(&mut self) {
        self.phase = Phase::Restore;
        self.seq.next();
        self.snap = None;
    }
    fn finish(&mut self) {
        if self.phase == Phase::Restore {
            self.phase = Phase::Idle
        }
    }
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn lifecycle() {
        let mut s = Session::default();
        assert!(s.arm());
        assert!(!s.arm());
        s.ready();
        s.press((-100, 10), 2.);
        s.motion((-106, 18));
        assert_eq!(s.phase, Phase::Pressed);
        s.motion((-107, 18));
        assert_eq!(s.phase, Phase::Dragging);
        let d = PhysicalRect {
            x: -200,
            y: 0,
            w: 400,
            h: 300,
        };
        assert!(s.lock((-80, 40), d, &[]).is_some());
        assert_eq!(s.phase, Phase::Committing);
        assert!(s.lock((0, 0), d, &[]).is_none());
        s.restore();
        assert!(!s.arm());
        s.finish();
        assert!(s.arm())
    }
    #[test]
    fn all_directions_and_full_screen() {
        let d = PhysicalRect {
            x: -50,
            y: -50,
            w: 100,
            h: 100,
        };
        for (x, y) in [(1, 1), (1, -1), (-1, 1), (-1, -1)] {
            let mut s = Session::default();
            s.arm();
            s.ready();
            s.press((0, 0), 1.);
            let r = s.lock((20 * x, 15 * y), d, &[]).unwrap().rect;
            assert_eq!(
                (r.x, r.y, r.w, r.h),
                ((20 * x).min(0), (15 * y).min(0), 20, 15)
            );
            s.restore();
            s.finish();
            s.arm();
            s.ready();
            s.press((-50, -50), 1.);
            assert!(s.lock((50, 50), d, &[]).is_none())
        }
    }
    #[test]
    fn private_fields() {
        for value in [
            "PID 1234",
            "PID=1234",
            "PID:1234",
            "HWND=0xABB",
            "HWND:0xABB",
            "x=-1920 y=540",
            "(-1920, 540)",
            "ww\nw.example.org",
            "PID\t1234",
            "Title\nPID=1234",
            "H\0WN\rD=0xABB",
            "https://example.org",
            r"C:\Users\test",
            "/Users/test",
            "HWND= 0xabb",
            "/home/a",
            "file:///C:/tmp",
            "\\\\network\\folder",
        ] {
            assert!(clean(value, 256).is_empty(), "{value:?}")
        }
        assert!(clean("prefix PID=1234", 9).is_empty());
        assert_eq!(clean("Rapid Edit", 128), "Rapid Edit");
        let c = PointContext {
            window_title: "C:\\User Data\\file".into(),
            control_name: "https://example.org".into(),
            accessible_text: "文".repeat(5000),
            ..Default::default()
        }
        .bounded();
        assert!(c.window_title.is_empty() && c.control_name.is_empty());
        assert_eq!(c.accessible_text.chars().count(), 4096);
        assert_eq!(
            serde_json::to_value(c).unwrap().as_object().unwrap().len(),
            6
        )
    }
    #[test]
    fn context_limits_count_unicode_characters() {
        let c = PointContext {
            app_name: "文".repeat(129),
            window_title: "文".repeat(257),
            control_type: "文".repeat(65),
            control_name: "文".repeat(129),
            ..Default::default()
        }
        .bounded();
        assert_eq!(c.app_name.chars().count(), 128);
        assert_eq!(c.window_title.chars().count(), 256);
        assert_eq!(c.control_type.chars().count(), 64);
        assert_eq!(c.control_name.chars().count(), 128);
    }
    #[test]
    fn dragging_back_inside_threshold_never_reactivates_snap() {
        let mut session = Session::default();
        session.arm();
        session.ready();
        let desktop = PhysicalRect::between((-1200, 0), (1200, 800));
        session.snap = Some(Candidate {
            rect: PhysicalRect::between((-20, 20), (100, 100)),
            context: PointContext::default(),
        });
        session.press((-10, 40), 1.5);
        session.motion((100, 100));
        let picked = session.lock((-8, 42), desktop, &[]).unwrap();
        assert_eq!(picked.rect.area(), 4);
        let wire = serde_json::to_value(picked.context).unwrap();
        assert_eq!(wire["selection_mode"], "rectangle");
        assert_eq!(wire["app_name"], "Desktop");
    }
}
