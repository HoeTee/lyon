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
    fn new(rect: PhysicalRect, mut context: PointContext, mode: &'static str) -> Self {
        context.selection_mode = mode;
        Self {
            rect,
            context: context.bounded(),
        }
    }
}
pub(super) struct Probe {
    pub point: Pixel,
    pub screen: PhysicalRect,
    pub window: PhysicalRect,
    pub context: PointContext,
}
pub(super) fn resolve(
    drag: Option<PhysicalRect>,
    probe: Option<&Probe>,
    control: Option<Candidate>,
    visual: Option<(PhysicalRect, u8)>,
) -> Option<Candidate> {
    if let Some(r) = drag {
        return (r.w > 0 && r.h > 0).then(|| Candidate::new(r, PointContext::default(), "region"));
    }
    let p = probe?;
    let valid = |r: PhysicalRect| {
        r.w >= 5 && r.h >= 5 && r.contains(p.point) && r.clip(p.window) == Some(r)
    };
    if let Some(c) = control {
        if valid(c.rect)
            && c.rect.area() < p.window.area() / 2
            && c.rect.area() < p.screen.area() / 3
            && !matches!(
                c.context.control_type.as_str(),
                "Pane" | "Image" | "Document" | "Window" | ""
            )
        {
            return Some(Candidate::new(c.rect, c.context, "control"));
        }
    }
    if let Some((r, score)) = visual {
        if score >= 65 && valid(r) && r.area() < p.screen.area() / 2 {
            return Some(Candidate::new(r, p.context.clone(), "visual"));
        }
    }
    (valid(p.window)
        && p.window.area() < p.screen.area() * 8 / 10
        && !p.context.window_title.is_empty())
    .then(|| Candidate::new(p.window, p.context.clone(), "window"))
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
            "control",
        )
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
