//! Capture through xcap: a ScreenCaptureKit stream on macOS, DXGI desktop
//! duplication on Windows. Both deliver frames only when the screen changes.

use std::sync::mpsc::RecvTimeoutError;
use std::time::Duration;

use anyhow::{Context, Result, anyhow};
use xcap::{
    FrameBufferPool, FrameReceiver, Monitor, OutputSize, VideoRecorder, VideoRecorderOptions,
};

use super::{CaptureOptions, Capturer, Display, Frame, PixelOrder};

fn describe(err: xcap::XCapError) -> anyhow::Error {
    let message = err.to_string();
    if cfg!(target_os = "macos") {
        anyhow!(
            "{message}. The agent needs the Screen Recording permission (System Settings → Privacy & Security → Screen & System Audio Recording)"
        )
    } else {
        anyhow!(message)
    }
}

pub fn displays() -> Result<Vec<Display>> {
    let monitors = Monitor::all().map_err(describe)?;
    let mut displays = Vec::with_capacity(monitors.len());
    for monitor in monitors {
        displays.push(Display {
            id: monitor.id().map_err(describe)?,
            name: monitor.name().unwrap_or_default(),
            x: monitor.x().map_err(describe)?,
            y: monitor.y().map_err(describe)?,
            width: monitor.width().map_err(describe)?,
            height: monitor.height().map_err(describe)?,
            scale: monitor.scale_factor().unwrap_or(1.0),
            primary: monitor.is_primary().unwrap_or(false),
        });
    }
    if displays.is_empty() {
        anyhow::bail!("no displays found");
    }
    if !displays.iter().any(|d| d.primary) {
        displays[0].primary = true;
    }
    Ok(displays)
}

pub struct XcapCapturer {
    recorder: VideoRecorder,
    frames: FrameReceiver,
    pool: FrameBufferPool,
    logical: bool,
}

impl XcapCapturer {
    pub fn open(display: &Display, options: &CaptureOptions) -> Result<Self> {
        let monitor = Monitor::all()
            .map_err(describe)?
            .into_iter()
            .find(|m| m.id().ok() == Some(display.id))
            .context("the display is no longer connected")?;
        // ScreenCaptureKit scales in the compositor, which is far cheaper
        // than scaling afterwards. Other platforms ignore the request.
        let logical = options.logical && cfg!(target_os = "macos") && display.scale > 1.0;
        let pool = FrameBufferPool::new(4);
        let recorder_options = VideoRecorderOptions::default()
            .fps(options.fps.clamp(1, 60))
            .captures_cursor(true)
            .excludes_own_windows(false)
            .output_size(if logical {
                OutputSize::Logical
            } else {
                OutputSize::Native
            })
            .channel_capacity(2)
            .buffer_pool(pool.clone());
        let (recorder, frames) = monitor
            .video_recorder_with_options(recorder_options)
            .map_err(describe)?;
        recorder.start().map_err(describe)?;
        Ok(Self {
            recorder,
            frames,
            pool,
            logical,
        })
    }
}

impl Capturer for XcapCapturer {
    fn next_frame(&mut self, timeout: Duration) -> Result<Option<Frame>> {
        let mut frame = match self.frames.recv_timeout(timeout) {
            Ok(frame) => frame,
            Err(RecvTimeoutError::Timeout) => return Ok(None),
            Err(RecvTimeoutError::Disconnected) => anyhow::bail!("screen capture stopped"),
        };
        // Skip to the newest frame when several are waiting.
        while let Ok(newer) = self.frames.try_recv() {
            self.pool.recycle(std::mem::take(&mut frame.raw));
            frame = newer;
        }
        if frame.raw.is_empty() {
            // HDR frames are not requested; treat anything else as no change.
            return Ok(None);
        }
        Ok(Some(Frame {
            width: frame.width,
            height: frame.height,
            stride: frame.width as usize * 4,
            order: PixelOrder::Rgba,
            data: frame.raw,
        }))
    }

    fn recycle(&mut self, frame: Frame) {
        self.pool.recycle(frame.data);
    }

    fn logical(&self) -> bool {
        self.logical
    }
}

impl Drop for XcapCapturer {
    fn drop(&mut self) {
        let _ = self.recorder.stop();
    }
}
