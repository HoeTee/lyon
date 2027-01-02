use super::PhysicalRect;
use base64::prelude::*;

#[cfg(not(windows))]
pub(super) fn pixels(_: PhysicalRect) -> Result<Vec<u8>, String> {
    Err("Screen capture requires Windows".into())
}
#[cfg(windows)]
pub(super) fn pixels(r: PhysicalRect) -> Result<Vec<u8>, String> {
    use windows::Win32::Graphics::Gdi::*;
    if r.w <= 0 || r.h <= 0 || r.area() > 64_000_000 {
        return Err("Invalid capture size".into());
    }
    let info = BITMAPINFO {
        bmiHeader: BITMAPINFOHEADER {
            biSize: size_of::<BITMAPINFOHEADER>() as u32,
            biWidth: r.w,
            biHeight: -r.h,
            biPlanes: 1,
            biBitCount: 32,
            biCompression: BI_RGB.0,
            ..Default::default()
        },
        ..Default::default()
    };
    // A top-down DIB gives direct BGRA access without a second GetDIBits conversion.
    unsafe {
        use windows::Win32::UI::HiDpi::*;
        let old = SetThreadDpiAwarenessContext(DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2);
        let screen = GetDC(None);
        if screen.is_invalid() {
            let _ = SetThreadDpiAwarenessContext(old);
            return Err("No desktop DC".into());
        }
        let dc = CreateCompatibleDC(Some(screen));
        let mut bits = std::ptr::null_mut();
        let result = CreateDIBSection(Some(screen), &info, DIB_RGB_COLORS, &mut bits, None, 0)
            .ok()
            .and_then(|bitmap| {
                let prev = SelectObject(dc, bitmap.into());
                let data = if !prev.is_invalid()
                    && !bits.is_null()
                    && BitBlt(
                        dc,
                        0,
                        0,
                        r.w,
                        r.h,
                        Some(screen),
                        r.x,
                        r.y,
                        SRCCOPY | CAPTUREBLT,
                    )
                    .is_ok()
                    && GdiFlush().as_bool()
                {
                    Some(
                        std::slice::from_raw_parts(bits.cast::<u8>(), r.area() as usize * 4)
                            .to_vec(),
                    )
                } else {
                    None
                };
                if !prev.is_invalid() {
                    let _ = SelectObject(dc, prev);
                }
                let _ = DeleteObject(bitmap.into());
                data
            });
        let _ = DeleteDC(dc);
        ReleaseDC(None, screen);
        let _ = SetThreadDpiAwarenessContext(old);
        result.ok_or_else(|| "Desktop capture failed".into())
    }
}
const LIMIT: usize = 3_500_000;
pub(super) fn encode(r: PhysicalRect, bgra: &[u8]) -> Result<String, String> {
    if r.w <= 0 || r.h <= 0 || r.area() > 64_000_000 || bgra.len() != r.area() as usize * 4 {
        return Err("Invalid region".into());
    }
    let (mut w, mut h) = (r.w as usize, r.h as usize);
    loop {
        let mut png = vec![];
        {
            let mut encoder = png::Encoder::new(&mut png, w as u32, h as u32);
            encoder.set_color(png::ColorType::Rgb);
            encoder.set_depth(png::BitDepth::Eight);
            encoder.set_compression(png::Compression::Fast);
            let mut writer = encoder.write_header().map_err(|e| e.to_string())?;
            let mut rgb = Vec::with_capacity(w * h * 3);
            for y in 0..h {
                let row = y * r.h as usize / h * r.w as usize;
                for x in 0..w {
                    let i = 4 * (row + x * r.w as usize / w);
                    rgb.extend_from_slice(&[bgra[i + 2], bgra[i + 1], bgra[i]])
                }
            }
            writer.write_image_data(&rgb).map_err(|e| e.to_string())?;
            writer.finish().map_err(|e| e.to_string())?;
        }
        if png.len().div_ceil(3) * 4 <= LIMIT {
            return Ok(BASE64_STANDARD.encode(png));
        }
        w = (w * 3 / 4).max(1);
        h = (h * 3 / 4).max(1);
    }
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn png_budget_and_color() {
        let mut seed = 1u32;
        let data: Vec<u8> = (0..4_000_000)
            .map(|_| {
                seed = seed.wrapping_mul(1664525).wrapping_add(1013904223);
                (seed >> 24) as u8
            })
            .collect();
        let enc = encode(
            PhysicalRect {
                x: -100,
                y: 0,
                w: 1000,
                h: 1000,
            },
            &data,
        )
        .unwrap();
        assert!(enc.len() <= LIMIT);
        let mut reader =
            png::Decoder::new(std::io::Cursor::new(BASE64_STANDARD.decode(enc).unwrap()))
                .read_info()
                .unwrap();
        let mut out = vec![0; reader.output_buffer_size().unwrap()];
        let info = reader.next_frame(&mut out).unwrap();
        assert!(info.width < 1000);
        assert_eq!(out[..3], [data[2], data[1], data[0]])
    }
}
