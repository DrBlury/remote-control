//! Replays the operator's pointer and keyboard on this machine.

use std::collections::HashMap;

use enigo::{Axis, Button, Coordinate, Direction, Enigo, Key, Keyboard, Mouse, Settings};

/// Input in frame coordinates, as the viewer sends it.
#[derive(Debug)]
pub enum InputEvent {
    Pointer {
        x: f64,
        y: f64,
        buttons: u8,
    },
    Wheel {
        dx: i32,
        dy: i32,
    },
    Key {
        key: String,
        code: String,
        down: bool,
        /// Auto-repeat from the viewer's keyboard.
        repeat: bool,
    },
    Text(String),
    ReleaseAll,
}

/// Maps frame coordinates to the input coordinate space.
#[derive(Clone, Copy, Debug)]
pub struct Mapping {
    pub origin_x: i32,
    pub origin_y: i32,
    /// Input units per frame pixel.
    pub scale_x: f64,
    pub scale_y: f64,
    pub frame_width: u32,
    pub frame_height: u32,
}

impl Mapping {
    pub fn map(&self, x: f64, y: f64) -> (i32, i32) {
        let x = x.clamp(0.0, self.frame_width.saturating_sub(1) as f64);
        let y = y.clamp(0.0, self.frame_height.saturating_sub(1) as f64);
        (
            self.origin_x + (x * self.scale_x).round() as i32,
            self.origin_y + (y * self.scale_y).round() as i32,
        )
    }
}

const BUTTONS: [(u8, Button); 5] = [
    (1, Button::Left),
    (2, Button::Right),
    (4, Button::Middle),
    (8, Button::Back),
    (16, Button::Forward),
];

pub struct Injector {
    enigo: Enigo,
    buttons: u8,
    keys: HashMap<String, Key>,
}

impl Injector {
    pub fn new() -> Result<Self, String> {
        let settings = Settings {
            release_keys_when_dropped: true,
            ..Settings::default()
        };
        let enigo = Enigo::new(&settings).map_err(|err| {
            if cfg!(target_os = "macos") {
                format!(
                    "{err}. The agent needs the Accessibility permission (System Settings → Privacy & Security → Accessibility)"
                )
            } else {
                err.to_string()
            }
        })?;
        Ok(Self {
            enigo,
            buttons: 0,
            keys: HashMap::new(),
        })
    }

    pub fn apply(&mut self, event: InputEvent, mapping: Option<Mapping>) -> Result<(), String> {
        match event {
            InputEvent::Pointer { x, y, buttons } => {
                let Some(mapping) = mapping else {
                    return Ok(());
                };
                let (x, y) = mapping.map(x, y);
                self.enigo
                    .move_mouse(x, y, Coordinate::Abs)
                    .map_err(|e| e.to_string())?;
                self.set_buttons(buttons)
            }
            InputEvent::Wheel { dx, dy } => {
                if dy != 0 {
                    self.enigo
                        .scroll(dy.clamp(-50, 50), Axis::Vertical)
                        .map_err(|e| e.to_string())?;
                }
                if dx != 0 {
                    self.enigo
                        .scroll(dx.clamp(-50, 50), Axis::Horizontal)
                        .map_err(|e| e.to_string())?;
                }
                Ok(())
            }
            InputEvent::Key {
                key,
                code,
                down,
                repeat,
            } => {
                // The X server repeats held keys itself; other systems only
                // repeat what the keyboard sends.
                if repeat && cfg!(target_os = "linux") {
                    return Ok(());
                }
                if down {
                    let Some(mapped) = map_key(&key, &code) else {
                        return Ok(());
                    };
                    self.keys.insert(code, mapped);
                    self.enigo
                        .key(mapped, Direction::Press)
                        .map_err(|e| e.to_string())
                } else {
                    // Release what was pressed: Shift may have changed the
                    // character since.
                    let Some(mapped) = self.keys.remove(&code).or_else(|| map_key(&key, &code))
                    else {
                        return Ok(());
                    };
                    self.enigo
                        .key(mapped, Direction::Release)
                        .map_err(|e| e.to_string())
                }
            }
            InputEvent::Text(text) => self.enigo.text(&text).map_err(|e| e.to_string()),
            InputEvent::ReleaseAll => {
                self.release_all();
                Ok(())
            }
        }
    }

    fn set_buttons(&mut self, buttons: u8) -> Result<(), String> {
        let changed = self.buttons ^ buttons;
        for (bit, button) in BUTTONS {
            if changed & bit != 0 {
                let direction = if buttons & bit != 0 {
                    Direction::Press
                } else {
                    Direction::Release
                };
                self.enigo
                    .button(button, direction)
                    .map_err(|e| e.to_string())?;
            }
        }
        self.buttons = buttons;
        Ok(())
    }

    /// Lets go of every key and button still held.
    pub fn release_all(&mut self) {
        for (_, key) in self.keys.drain() {
            let _ = self.enigo.key(key, Direction::Release);
        }
        let _ = self.set_buttons(0);
    }
}

impl Drop for Injector {
    fn drop(&mut self) {
        self.release_all();
    }
}

/// Maps a browser `KeyboardEvent` (`key`, `code`) to a key to press.
pub fn map_key(key: &str, code: &str) -> Option<Key> {
    let named = match key {
        "Enter" => Key::Return,
        "Tab" => Key::Tab,
        "Backspace" => Key::Backspace,
        "Escape" => Key::Escape,
        "Delete" => Key::Delete,
        "Home" => Key::Home,
        "End" => Key::End,
        "PageUp" => Key::PageUp,
        "PageDown" => Key::PageDown,
        "ArrowUp" => Key::UpArrow,
        "ArrowDown" => Key::DownArrow,
        "ArrowLeft" => Key::LeftArrow,
        "ArrowRight" => Key::RightArrow,
        "Shift" if code == "ShiftRight" => Key::RShift,
        "Shift" => Key::LShift,
        "Control" if code == "ControlRight" => Key::RControl,
        "Control" => Key::LControl,
        "Alt" | "AltGraph" => Key::Alt,
        "Meta" | "OS" => Key::Meta,
        "CapsLock" => Key::CapsLock,
        "Help" => Key::Help,
        " " | "Spacebar" => Key::Space,
        #[cfg(not(target_os = "macos"))]
        "Insert" => Key::Insert,
        #[cfg(not(target_os = "macos"))]
        "PrintScreen" => Key::PrintScr,
        "F1" => Key::F1,
        "F2" => Key::F2,
        "F3" => Key::F3,
        "F4" => Key::F4,
        "F5" => Key::F5,
        "F6" => Key::F6,
        "F7" => Key::F7,
        "F8" => Key::F8,
        "F9" => Key::F9,
        "F10" => Key::F10,
        "F11" => Key::F11,
        "F12" => Key::F12,
        _ => {
            let mut chars = key.chars();
            return match (chars.next(), chars.next()) {
                (Some(c), None) => Some(Key::Unicode(c)),
                // "Dead", "Unidentified", "Process" and other keys without
                // a portable equivalent.
                _ => None,
            };
        }
    };
    Some(named)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn maps_browser_keys() {
        assert!(matches!(map_key("Enter", "Enter"), Some(Key::Return)));
        assert!(matches!(map_key("Shift", "ShiftRight"), Some(Key::RShift)));
        assert!(matches!(map_key("a", "KeyA"), Some(Key::Unicode('a'))));
        assert!(matches!(map_key("Ä", "Quote"), Some(Key::Unicode('Ä'))));
        assert!(matches!(map_key(" ", "Space"), Some(Key::Space)));
        assert!(map_key("Dead", "BracketLeft").is_none());
        assert!(map_key("Unidentified", "").is_none());
    }

    #[test]
    fn maps_frame_coordinates_to_screen_units() {
        // A 2560-pixel-wide display shown at half size, offset to the right.
        let mapping = Mapping {
            origin_x: 1440,
            origin_y: 0,
            scale_x: 2.0,
            scale_y: 2.0,
            frame_width: 1280,
            frame_height: 800,
        };
        assert_eq!(mapping.map(0.0, 0.0), (1440, 0));
        assert_eq!(mapping.map(640.0, 400.0), (2720, 800));
        assert_eq!(mapping.map(5000.0, -3.0), (1440 + 2558, 0));
    }
}
