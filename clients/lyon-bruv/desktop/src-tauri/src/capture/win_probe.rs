use super::*;
#[cfg(not(windows))]
pub(super) fn probe(_: Pixel, _: PhysicalRect) -> Option<Candidate> {
    None
}
#[cfg(windows)]
pub(super) use native::{probe, window_identity};
#[cfg(not(windows))]
pub(super) fn window_identity(_: Pixel) -> Option<PointContext> {
    None
}
#[cfg(windows)]
mod native {
    use super::*;
    use resolver::Probe;
    use windows::{
        core::{Interface, BOOL},
        Win32::{
            Foundation::{CloseHandle, HWND, LPARAM, POINT, RECT},
            Graphics::Dwm::*,
            System::{Com::*, ProcessStatus::GetModuleBaseNameW, Threading::*, Variant::VARIANT},
            UI::{Accessibility::*, HiDpi::*, WindowsAndMessaging::*},
        },
    };
    fn bounds(r: RECT) -> PhysicalRect {
        PhysicalRect {
            x: r.left,
            y: r.top,
            w: r.right.saturating_sub(r.left),
            h: r.bottom.saturating_sub(r.top),
        }
    }
    struct Hit {
        point: Pixel,
        window: Option<(HWND, u32, PhysicalRect)>,
    }
    unsafe extern "system" fn visit(hwnd: HWND, data: LPARAM) -> BOOL {
        // EnumWindows calls synchronously with the stack-owned Hit.
        let hit = &mut *(data.0 as *mut Hit);
        let mut pid = 0;
        GetWindowThreadProcessId(hwnd, Some(&mut pid));
        if pid == std::process::id() || !IsWindowVisible(hwnd).as_bool() || IsIconic(hwnd).as_bool()
        {
            return true.into();
        }
        let mut r = RECT::default();
        let mut cloaked = 0u32;
        let _ = DwmGetWindowAttribute(hwnd, DWMWA_CLOAKED, (&mut cloaked as *mut u32).cast(), 4);
        if cloaked != 0
            || DwmGetWindowAttribute(
                hwnd,
                DWMWA_EXTENDED_FRAME_BOUNDS,
                (&mut r as *mut RECT).cast(),
                size_of::<RECT>() as u32,
            )
            .or_else(|_| GetWindowRect(hwnd, &mut r))
            .is_err()
        {
            return true.into();
        }
        if bounds(r).contains(hit.point) {
            hit.window = Some((hwnd, pid, bounds(r)));
            return false.into();
        }
        true.into()
    }
    unsafe fn identity(hwnd: HWND, pid: u32) -> PointContext {
        let mut name = [0u16; 260];
        let mut title = [0u16; 512];
        let n = GetWindowTextW(hwnd, &mut title) as usize;
        let app = if let Ok(proc) =
            OpenProcess(PROCESS_QUERY_INFORMATION | PROCESS_VM_READ, false, pid)
        {
            let len = GetModuleBaseNameW(proc, None, &mut name) as usize;
            let _ = CloseHandle(proc);
            String::from_utf16_lossy(&name[..len])
        } else {
            String::new()
        };
        let app_name = match app.trim_end_matches(".exe") {
            "msedge" => "Microsoft Edge",
            "Microsoft.Photos" => "Photos",
            "explorer" => "File Explorer",
            other => other,
        }
        .to_owned();
        PointContext {
            app_name,
            window_title: String::from_utf16_lossy(&title[..n]),
            ..Default::default()
        }
        .bounded()
    }
    unsafe fn element(hwnd: HWND, pid: u32, (x, y): Pixel) -> Option<IUIAutomationElement> {
        let u: IUIAutomation = CoCreateInstance(&CUIAutomation, None, CLSCTX_INPROC_SERVER).ok()?;
        if let Ok(e) = u.ElementFromPoint(POINT { x, y }) {
            if e.CurrentProcessId().ok()? as u32 == pid {
                return Some(e);
            }
        }
        // The interactive overlay can win the system hit test. Descend the external HWND instead.
        let mut e = u.ElementFromHandle(hwnd).ok()?;
        let walker = u.ControlViewWalker().ok()?;
        let mut budget = 80;
        'tree: while budget > 0 {
            let mut child = walker.GetFirstChildElement(&e);
            while let Ok(c) = child {
                budget -= 1;
                if c.CurrentBoundingRectangle()
                    .is_ok_and(|r| bounds(r).contains((x, y)))
                    && !c.CurrentIsOffscreen().is_ok_and(|b| b.as_bool())
                {
                    e = c;
                    continue 'tree;
                }
                if budget == 0 {
                    break;
                }
                child = walker.GetNextSiblingElement(&c)
            }
            break;
        }
        Some(e)
    }
    unsafe fn control(e: &IUIAutomationElement, p: &Probe) -> Option<Candidate> {
        let rect = bounds(e.CurrentBoundingRectangle().ok()?);
        let role = e.CurrentControlType().ok()?;
        if [
            UIA_PaneControlTypeId,
            UIA_ImageControlTypeId,
            UIA_DocumentControlTypeId,
            UIA_WindowControlTypeId,
        ]
        .contains(&role)
            || !rect.contains(p.point)
            || rect.area() >= p.window.area() / 2
        {
            return None;
        }
        let mut context = p.context.clone();
        context.control_type = e.CurrentLocalizedControlType().ok()?.to_string();
        context.control_name = e.CurrentName().map(|s| s.to_string()).unwrap_or_default();
        let value = e
            .GetCurrentPatternAs::<IUIAutomationValuePattern>(UIA_ValuePatternId)
            .and_then(|v| v.CurrentValue())
            .or_else(|_| {
                e.GetCurrentPatternAs::<IUIAutomationTextPattern>(UIA_TextPatternId)?
                    .DocumentRange()?
                    .GetText(4096)
            });
        if let Ok(v) = value {
            context.accessible_text = String::from_utf16_lossy(&v[..v.len().min(4096)])
        }
        Some(Candidate { rect, context })
    }
    unsafe fn msaa(hwnd: HWND, p: &Probe) -> Result<Option<Candidate>, ()> {
        let mut raw = std::ptr::null_mut();
        if AccessibleObjectFromWindow(hwnd, OBJID_CLIENT.0 as u32, &IAccessible::IID, &mut raw)
            .is_err()
            || raw.is_null()
        {
            return Ok(None);
        }
        let acc = IAccessible::from_raw(raw);
        let Ok(child) = acc.accHitTest(p.point.0, p.point.1) else {
            return Ok(None);
        };
        let (acc, id) = if let Ok(obj) =
            windows::core::IUnknown::try_from(&child).and_then(|o| o.cast::<IAccessible>())
        {
            (obj, VARIANT::from(0i32))
        } else {
            (acc, child)
        };
        if acc
            .get_accState(&id)
            .ok()
            .and_then(|s| u32::try_from(&s).ok())
            .is_some_and(|s| s & 0x20000000 != 0)
        {
            return Err(());
        }
        let mut rect = PhysicalRect::default();
        if acc
            .accLocation(&mut rect.x, &mut rect.y, &mut rect.w, &mut rect.h, &id)
            .is_err()
        {
            return Ok(None);
        }
        let mut context = p.context.clone();
        context.control_type = "MSAA".into();
        context.control_name = acc
            .get_accName(&id)
            .map(|s| s.to_string())
            .unwrap_or_default();
        Ok(Some(Candidate { rect, context }))
    }
    unsafe fn window_at(point: Pixel) -> Option<(HWND, u32, PhysicalRect)> {
        let mut hit = Hit {
            point,
            window: None,
        };
        let _ = EnumWindows(Some(visit), LPARAM((&mut hit as *mut Hit) as isize));
        hit.window
    }
    pub(in crate::capture) fn window_identity(point: Pixel) -> Option<PointContext> {
        unsafe {
            let old = SetThreadDpiAwarenessContext(DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2);
            let result = window_at(point).map(|(hwnd, pid, _)| identity(hwnd, pid));
            let _ = SetThreadDpiAwarenessContext(old);
            result
        }
    }
    unsafe fn inspect(point: Pixel, screen: PhysicalRect) -> Option<Candidate> {
        let (hwnd, pid, window) = window_at(point)?;
        let p = Probe {
            point,
            screen,
            window,
            context: identity(hwnd, pid),
        };
        let fine = if let Some(e) = element(hwnd, pid, point) {
            if e.CurrentIsPassword().is_ok_and(|v| v.as_bool()) {
                return None;
            }
            control(&e, &p)
        } else {
            msaa(hwnd, &p).ok()?
        };
        if let Some(c) = fine.and_then(|c| p.fine(c)) {
            return Some(c);
        }
        let patch = PhysicalRect {
            x: point.0 - 512,
            y: point.1 - 384,
            w: 1024,
            h: 768,
        }
        .clip(screen)?
        .clip(window)?;
        let visual = win_capture::pixels(patch).ok().and_then(|bytes| {
            visual_regions::detect(&bytes, patch, point)
                .into_iter()
                .next()
        });
        resolver::resolve(None, Some(&p), None, visual)
    }
    pub(in crate::capture) fn probe(point: Pixel, screen: PhysicalRect) -> Option<Candidate> {
        unsafe {
            let old = SetThreadDpiAwarenessContext(DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2);
            let result = if CoInitializeEx(None, COINIT_MULTITHREADED).is_ok() {
                let c = inspect(point, screen);
                CoUninitialize();
                c
            } else {
                None
            };
            let _ = SetThreadDpiAwarenessContext(old);
            result
        }
    }
}
