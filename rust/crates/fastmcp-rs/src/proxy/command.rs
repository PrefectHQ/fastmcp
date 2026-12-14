use super::{ProxyTarget, Result, Target, forward};
use crate::{client::Client, middleware::RequestError};
use std::{env, fmt, process::Command, sync::Arc, time::Duration};
use tokio::{sync::Mutex, time::Instant};

#[cfg(not(windows))]
const INHERIT: &[&str] = &["HOME", "LOGNAME", "PATH", "SHELL", "TERM", "USER"];
#[cfg(windows)]
const INHERIT: &[&str] = &[
    "APPDATA",
    "HOMEDRIVE",
    "HOMEPATH",
    "LOCALAPPDATA",
    "PATH",
    "PATHEXT",
    "PROCESSOR_ARCHITECTURE",
    "SYSTEMDRIVE",
    "SYSTEMROOT",
    "TEMP",
    "USERNAME",
    "USERPROFILE",
];

/// A lazy stdio backend with a bounded startup time and one shared process.
pub struct ProxyCommand {
    command: Command,
    timeout: Duration,
    process: Mutex<Process>,
    shutdown: tokio::sync::watch::Sender<()>,
}

impl fmt::Debug for ProxyCommand {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("ProxyCommand")
            .field("timeout", &self.timeout)
            .finish_non_exhaustive()
    }
}

#[derive(Default)]
struct Process {
    client: Option<Arc<Client>>,
    retry: Option<(Instant, Duration)>,
}

impl ProxyCommand {
    /// Use the program, arguments, directory and explicit environment entries
    /// of a command. Only the MCP SDK's standard environment is inherited.
    pub fn new(command: Command) -> Self {
        Self {
            command,
            timeout: Duration::from_secs(60),
            process: Mutex::default(),
            shutdown: tokio::sync::watch::Sender::new(()),
        }
    }

    /// How long to allow for backend discovery, by default one minute.
    #[must_use]
    pub fn start_timeout(mut self, timeout: Duration) -> Self {
        self.timeout = timeout;
        self
    }

    fn program(&self) -> Result<Command> {
        let mut program = Command::new(self.command.get_program());
        program.args(self.command.get_args()).env_clear();
        if let Some(dir) = self.command.get_current_dir() {
            program.current_dir(dir);
        }
        program.envs(INHERIT.iter().filter_map(|name| {
            env::var_os(name)
                .filter(|value| !value.as_encoded_bytes().starts_with(b"()"))
                .map(|value| (name, value))
        }));
        for (key, value) in self.command.get_envs() {
            if key.is_empty() || key.as_encoded_bytes().contains(&b'=') {
                return Err(RequestError::new("Invalid program environment key"));
            }
            if let Some(value) = value {
                program.env(key, value);
            } else {
                program.env_remove(key);
            }
        }
        Ok(program)
    }

    pub(super) async fn connect(&self) -> Result<Arc<Client>> {
        let mut shutdown = self.shutdown.subscribe();
        tokio::select! {
            biased;
            _ = shutdown.changed() => Err(forward::failed()),
            client=self.start() => client,
        }
    }

    async fn start(&self) -> Result<Arc<Client>> {
        // Only requests that need this program wait on its discovery. Each
        // waiter, including the one starting the process, can cancel independently.
        let mut process = self.process.lock().await;
        if let Some(client) = &process.client
            && !client.peer().is_transport_closed()
        {
            return Ok(client.clone());
        }
        if let Some((until, _)) = process.retry
            && until > Instant::now()
        {
            return Err(RequestError::new(format!(
                "Backend start failed, retry in {:?}",
                until.saturating_duration_since(Instant::now())
            )));
        }
        let started = Client::builder()
            .init_timeout(self.timeout)
            .connect(self.program()?)
            .await;
        let client = started.map_err(|_| {
            let delay = process.retry.map_or(Duration::from_millis(100), |(_, d)| {
                (d * 2).min(Duration::from_secs(30))
            });
            process.retry = Some((Instant::now() + delay, delay));
            forward::failed()
        })?;
        let client = Arc::new(client);
        process.client = Some(client.clone());
        process.retry = None;
        Ok(client)
    }

    pub(super) async fn stop(&self) {
        self.shutdown.send_replace(());
        let client = self.process.lock().await.client.take();
        if let Some(client) = client.and_then(Arc::into_inner) {
            let _ = tokio::time::timeout(Duration::from_secs(2), client.close()).await;
        }
    }
}

impl From<Command> for ProxyTarget {
    fn from(command: Command) -> Self {
        ProxyCommand::new(command).into()
    }
}

impl From<ProxyCommand> for ProxyTarget {
    fn from(command: ProxyCommand) -> Self {
        Self(Target::Command(Box::new(command)))
    }
}
