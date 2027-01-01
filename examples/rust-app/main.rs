#[path = "../../sdk/rust/norestart.rs"]
mod norestart;

use std::thread;
use std::time::Duration;

fn main() {
    let _handle = norestart::spawn_listener("rust-app", |payload| {
        println!("[rust-app] hot reload: {payload}");
    });
    println!("rust-app listening for norestart events (Ctrl+C to stop)");
    loop {
        thread::sleep(Duration::from_secs(1));
    }
}
