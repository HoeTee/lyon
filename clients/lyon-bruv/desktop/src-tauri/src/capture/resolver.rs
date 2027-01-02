use super::*;
#[derive(Default)]
pub(super) struct Sequence(u64);
impl Sequence {
    pub fn next(&mut self) -> u64 {
        self.0 += 1;
        self.0
    }
    pub fn current(&self, n: u64) -> bool {
        self.0 == n
    }
}
#[derive(Clone, Debug)]
pub(super) struct Candidate {
    pub rect: PhysicalRect,
    pub context: PointContext,
}
impl Candidate {
    fn new(rect: PhysicalRect, mut context: PointContext, mode: SelectionMode) -> Self {
        context.selection_mode = mode;
        Self {
            rect,
            context: context.bounded(),
        }
    }
    pub fn into_context(self, lookup: impl FnOnce(Pixel) -> Option<PointContext>) -> PointContext {
        if self.context.selection_mode == SelectionMode::Snap {
            return self.context;
        }
        let r = self.rect;
        let mut context = lookup((r.x + r.w / 2, r.y + r.h / 2)).unwrap_or_default();
        context.selection_mode = SelectionMode::Rectangle;
        context.bounded()
    }
}
pub(super) struct Probe {
    pub point: Pixel,
    pub screen: PhysicalRect,
    pub window: PhysicalRect,
    pub context: PointContext,
}
impl Probe {
    fn valid(&self, r: PhysicalRect) -> bool {
        r.w >= 5 && r.h >= 5 && r.contains(self.point) && r.clip(self.window) == Some(r)
    }
    pub fn fine(&self, c: Candidate) -> Option<Candidate> {
        (self.valid(c.rect)
            && c.rect.area() < self.window.area() / 2
            && c.rect.area() < self.screen.area() / 3
            && !matches!(
                c.context.control_type.as_str(),
                "Pane" | "Image" | "Document" | "Window" | ""
            ))
        .then(|| Candidate::new(c.rect, c.context, SelectionMode::Snap))
    }
}
pub(super) fn resolve(
    drag: Option<PhysicalRect>,
    probe: Option<&Probe>,
    control: Option<Candidate>,
    visual: Option<(PhysicalRect, u8)>,
) -> Option<Candidate> {
    if let Some(r) = drag {
        return (r.w > 0 && r.h > 0)
            .then(|| Candidate::new(r, PointContext::default(), SelectionMode::Rectangle));
    }
    let p = probe?;
    if let Some(c) = control.and_then(|c| p.fine(c)) {
        return Some(c);
    }
    if let Some((r, score)) = visual {
        if score >= 65 && p.valid(r) && r.area() < p.screen.area() / 2 {
            return Some(Candidate::new(r, p.context.clone(), SelectionMode::Snap));
        }
    }
    (p.valid(p.window)
        && p.window.area() < p.screen.area() * 8 / 10
        && !p.context.window_title.is_empty())
    .then(|| Candidate::new(p.window, p.context.clone(), SelectionMode::Snap))
}
#[cfg(test)]
mod tests {
    use super::*;
    fn rect(n: i32) -> PhysicalRect {
        PhysicalRect {
            w: n,
            h: n,
            ..Default::default()
        }
    }
    fn probe() -> Probe {
        Probe {
            point: (5, 5),
            screen: rect(1000),
            window: rect(600),
            context: PointContext {
                window_title: "Photos".into(),
                ..Default::default()
            },
        }
    }
    fn control(role: &str, n: i32) -> Candidate {
        Candidate::new(
            rect(n),
            PointContext {
                control_type: role.into(),
                ..Default::default()
            },
            SelectionMode::Snap,
        )
    }
    #[test]
    fn emitted_modes_and_rectangle_identity() {
        let p = probe();
        for candidate in [
            resolve(None, Some(&p), Some(control("Button", 60)), None),
            resolve(None, Some(&p), Some(control("MSAA", 60)), None),
            resolve(None, Some(&p), None, Some((rect(80), 90))),
            resolve(None, Some(&p), None, None),
        ] {
            let context = candidate
                .unwrap()
                .into_context(|_| panic!("unexpected lookup"));
            assert_eq!(
                serde_json::to_value(context).unwrap()["selection_mode"],
                "snap"
            );
        }
        let drag = resolve(
            Some(PhysicalRect::between((-80, 20), (20, 60))),
            None,
            None,
            None,
        )
        .unwrap();
        assert_eq!(drag.clone().into_context(|_| None).app_name, "Desktop");
        let context = drag.into_context(|center| {
            assert_eq!(center, (-30, 40));
            Some(PointContext {
                app_name: "Editor".into(),
                window_title: "Draft".into(),
                ..Default::default()
            })
        });
        let wire = serde_json::to_value(context).unwrap();
        assert_eq!(wire["selection_mode"], "rectangle");
        assert_eq!(wire["app_name"], "Editor");
        assert_eq!(wire["window_title"], "Draft");
    }
    #[test]
    fn drag_wins_even_if_empty() {
        for n in [0, 20] {
            let c = resolve(
                Some(rect(n)),
                Some(&probe()),
                Some(control("Button", 60)),
                Some((rect(80), 90)),
            );
            assert_eq!(c.map(|c| c.rect), (n > 0).then(|| rect(n)))
        }
    }
    #[test]
    fn fine_wins() {
        assert_eq!(
            resolve(
                None,
                Some(&probe()),
                Some(control("Button", 60)),
                Some((rect(80), 90))
            )
            .unwrap()
            .rect,
            rect(60)
        )
    }
    #[test]
    fn images_defer() {
        for role in ["Image", "Pane", "Document", "Button"] {
            assert_eq!(
                resolve(
                    None,
                    Some(&probe()),
                    Some(control(role, 580)),
                    Some((rect(80), 90))
                )
                .unwrap()
                .rect,
                rect(80)
            )
        }
    }
    #[test]
    fn window_fallback() {
        assert_eq!(
            resolve(None, Some(&probe()), None, Some((rect(80), 30)))
                .unwrap()
                .rect,
            rect(600)
        )
    }
    #[test]
    fn no_giant_box() {
        let mut p = probe();
        p.window = p.screen;
        assert!(resolve(None, Some(&p), None, None).is_none());
        assert!(resolve(None, None, None, None).is_none())
    }
    #[test]
    fn stale() {
        let mut s = Sequence::default();
        let old = s.next();
        let new = s.next();
        assert!(!s.current(old));
        assert!(s.current(new))
    }
}
