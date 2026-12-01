use std::path::{Path, PathBuf};

/// PATH as the sidecar should see it.
///
/// An app launched from Finder does not go through a login shell, so it inherits
/// the stub `/usr/bin:/bin:/usr/sbin:/sbin` and the agent's own tools — git,
/// ripgrep, node — are missing even though they work in the terminal. These are
/// the directories installers actually put them in; a terminal launch already has
/// them and the dedupe below leaves the inherited PATH alone.
pub fn from_env(home: &Path) -> String {
    augment(&std::env::var("PATH").unwrap_or_default(), home)
}

pub fn augment(inherited: &str, home: &Path) -> String {
    let sep = if cfg!(windows) { ";" } else { ":" };
    let mut parts: Vec<PathBuf> = inherited
        .split(sep)
        .filter(|p| !p.trim().is_empty())
        .map(PathBuf::from)
        .collect();

    let mut candidates: Vec<PathBuf> = if cfg!(windows) {
        vec![PathBuf::from(r"C:\Program Files\Git\cmd")]
    } else {
        vec![
            PathBuf::from("/opt/homebrew/bin"),
            PathBuf::from("/usr/local/bin"),
            home.join(".local/bin"),
            home.join(".cargo/bin"),
        ]
    };
    candidates.retain(|p| p.is_dir());
    for dir in candidates {
        if !parts.contains(&dir) {
            parts.push(dir);
        }
    }
    parts
        .iter()
        .map(|p| p.to_string_lossy().into_owned())
        .collect::<Vec<_>>()
        .join(sep)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn entries(got: &str) -> Vec<&str> {
        let sep = if cfg!(windows) { ";" } else { ":" };
        got.split(sep).filter(|e| !e.is_empty()).collect()
    }

    #[test]
    fn keeps_every_inherited_entry_and_adds_nothing_twice() {
        let sep = if cfg!(windows) { ";" } else { ":" };
        let inherited = format!("/somewhere/odd{sep}/bin");
        let got = augment(&inherited, Path::new("/nonexistent-home"));
        let listed = entries(&got);
        assert!(
            listed.contains(&"/somewhere/odd"),
            "lost the inherited head: {got}"
        );
        assert!(listed.contains(&"/bin"), "lost an inherited entry: {got}");
        let mut unique = listed.clone();
        unique.sort();
        unique.dedup();
        assert_eq!(listed.len(), unique.len(), "an entry appears twice: {got}");
    }

    #[test]
    fn an_empty_inherited_path_only_lists_directories_that_exist() {
        let got = augment("", Path::new("/nonexistent-home"));
        assert!(
            !got.starts_with(':') && !got.ends_with(':'),
            "a stray separator: {got}"
        );
        for entry in entries(&got) {
            assert!(
                Path::new(entry).is_dir(),
                "listed a missing directory {entry}"
            );
        }
    }

    #[test]
    fn a_local_bin_under_home_is_found() {
        let home = std::env::temp_dir().join(format!("copher-env-{}", std::process::id()));
        let bin = home.join(".local").join("bin");
        std::fs::create_dir_all(&bin).expect("created the fixture directory");
        let got = augment("", &home);
        let _ = std::fs::remove_dir_all(&home);
        assert!(
            entries(&got).contains(&bin.to_str().unwrap()),
            "{bin:?} was not added to {got}"
        );
    }
}
