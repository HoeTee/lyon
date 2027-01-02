use super::{PhysicalRect, Pixel};

// Trace closed high-contrast contours. Channel order (RGBA or BGRA) doesn't matter.
pub(super) fn detect(bytes: &[u8], patch: PhysicalRect, point: Pixel) -> Vec<(PhysicalRect, u8)> {
    if !patch.contains(point)
        || patch.area() > 2_000_000
        || bytes.len() != patch.area() as usize * 4
    {
        return vec![];
    }
    let (w, h) = (patch.w as usize, patch.h as usize);
    let contrast =
        |a: usize, b: usize| (0..3).any(|k| bytes[4 * a + k].abs_diff(bytes[4 * b + k]) >= 45);
    let mut edges = vec![false; w * h];
    for y in 0..h {
        for x in 0..w {
            let i = y * w + x;
            for j in [i + (x + 1 < w) as usize, i + w * (y + 1 < h) as usize] {
                if i != j && contrast(i, j) {
                    edges[i] = true;
                    edges[j] = true
                }
            }
        }
    }
    let mut out = vec![];
    let mut glyphs = vec![];
    let mut stack = vec![];
    for i in 0..edges.len() {
        if !edges[i] {
            continue;
        }
        let (mut l, mut r, mut t, mut b) = (i % w, i % w, i / w, i / w);
        stack.push(i);
        edges[i] = false;
        let mut count = 0;
        while let Some(j) = stack.pop() {
            let (x, y) = (j % w, j / w);
            count += 1;
            l = l.min(x);
            r = r.max(x);
            t = t.min(y);
            b = b.max(y);
            for v in y.saturating_sub(1)..=(y + 1).min(h - 1) {
                for u in x.saturating_sub(1)..=(x + 1).min(w - 1) {
                    let k = v * w + u;
                    if edges[k] {
                        edges[k] = false;
                        stack.push(k)
                    }
                }
            }
        }
        if l == 0 || t == 0 || r + 1 == w || b + 1 == h || r <= l + 1 || b <= t + 1 {
            continue;
        }
        let rect = PhysicalRect {
            x: patch.x + l as i32 + 1,
            y: patch.y + t as i32 + 1,
            w: (r - l - 1) as i32,
            h: (b - t - 1) as i32,
        };
        if rect.h <= 40 && rect.w <= 40 && rect.h >= 4 && glyphs.len() < 512 {
            glyphs.push(rect)
        }
        if !rect.contains(point) || rect.w < 22 || rect.h < 12 || count > 12 * (r - l + b - t) {
            continue;
        }
        // Require long edges on all four sides; permit antialiasing and rounded corners.
        let horizontal = |y| {
            (l + 1..r)
                .filter(|&x| contrast(y * w + x, (y + 1) * w + x))
                .count()
                * 100
                / (r - l - 1)
        };
        let vertical = |x| {
            (t + 1..b)
                .filter(|&y| contrast(y * w + x, y * w + x + 1))
                .count()
                * 100
                / (b - t - 1)
        };
        let sides = [
            horizontal(t),
            horizontal(b - 1),
            vertical(l),
            vertical(r - 1),
        ];
        let score = sides.iter().sum::<usize>() / 4;
        if score >= 48 && sides[0].min(sides[1]) >= 45 {
            out.push((rect, (70 + score * 3 / 10) as u8))
        }
    }
    // Join nearby glyph contours on the same line, including spaces under the pointer.
    glyphs.sort_by_key(|r| r.x);
    let mut line: Option<PhysicalRect> = None;
    let mut n = 0;
    for g in glyphs
        .into_iter()
        .filter(|r| point.1 >= r.y - 3 && point.1 < r.bottom() + 3)
    {
        let r = match line {
            Some(a) if g.x <= a.right() + 14 => PhysicalRect::between(
                (a.x, a.y.min(g.y)),
                (a.right().max(g.right()), a.bottom().max(g.bottom())),
            ),
            _ => {
                n = 0;
                g
            }
        };
        n += 1;
        line = Some(r);
        if n >= 3 && r.contains(point) {
            out.retain(|(_, score)| *score > 65);
            out.push((r, 65))
        }
    }
    out.sort_by_key(|(r, s)| (*s == 65, r.area()));
    out
}
#[cfg(test)]
mod tests {
    use super::*;
    fn sample(color: [u8; 4], border: bool, rounded: bool) {
        let patch = PhysicalRect {
            x: -120,
            y: 10,
            w: 180,
            h: 100,
        };
        let mut bytes = vec![255; 180 * 100 * 4];
        for y in 25i32..75 {
            for x in 30i32..150 {
                let dx = (x - 30).min(149 - x);
                let dy = (y - 25).min(74 - y);
                if (border && dx.min(dy) > 1)
                    || (rounded && (8 - dx).max(0).pow(2) + (8 - dy).max(0).pow(2) > 64)
                {
                    continue;
                }
                let i = (y * 180 + x) as usize * 4;
                bytes[i..i + 4].copy_from_slice(&color)
            }
        }
        let result = detect(&bytes, patch, (-30, 60));
        if color == [255; 4] {
            assert!(result.is_empty())
        } else {
            assert_eq!(
                result[0].0,
                PhysicalRect {
                    x: -90,
                    y: 35,
                    w: 120,
                    h: 50
                }
            )
        }
    }
    #[test]
    fn orange() {
        sample([224, 111, 49, 255], false, true)
    }
    #[test]
    fn blue() {
        sample([30, 70, 255, 255], false, false)
    }
    #[test]
    fn card() {
        sample([0, 0, 0, 255], true, false)
    }
    #[test]
    fn blank() {
        sample([255; 4], false, false)
    }
    #[test]
    fn words() {
        let mut b = vec![255; 100 * 50 * 4];
        for x in [20, 29, 38, 47] {
            for y in 15..30 {
                b[(y * 100 + x) * 4..(y * 100 + x + 5) * 4].fill(0)
            }
        }
        assert_eq!(
            detect(
                &b,
                PhysicalRect {
                    x: 0,
                    y: 0,
                    w: 100,
                    h: 50
                },
                (35, 20)
            )[0]
            .0
            .w,
            32
        )
    }
}
