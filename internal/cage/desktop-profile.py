"""Resolve one stopped Desktop's profile under the launch lock."""
from contextlib import closing
import json
import os
from pathlib import Path
import runpy
import shutil
import sqlite3
import sys
import tempfile
import time


# Older Desktop versions wrote these files to the default directory even
# when the Electron profile lived elsewhere. Unknown files may be user data.
SETTINGS = {"claude_desktop_config.json", "os-entry-points.json"}
CACHES = {"logs", "Crashpad", "Cache", "Code Cache", "GPUCache", "DawnGraphiteCache", "DawnWebGPUCache"}


def cookie_status(path):
    # Only inspect metadata of a stopped, checkpointed Chromium store. A
    # future expiry is a hint, never proof that the server accepts a login.
    if path.is_symlink() or not path.is_file() or any(
            os.path.lexists(str(path) + suffix) for suffix in ("-wal", "-shm", "-journal")):
        return None
    now = (int(time.time()) + 11644473600) * 1_000_000  # Chromium epoch: 1601
    try:
        with closing(sqlite3.connect(path.as_uri() + "?mode=ro&immutable=1", uri=True)) as db:
            db.execute("PRAGMA trusted_schema=OFF")
            total, expired = db.execute(
                "SELECT count(*), count(CASE WHEN has_expires=1 AND typeof(expires_utc)='integer' "
                "AND expires_utc>0 AND expires_utc<=? THEN 1 END) FROM cookies", (now,)).fetchone()
            if total == expired:
                return "expired"
            if db.execute(
                    "SELECT 1 FROM cookies WHERE host_key IN ('claude.ai','.claude.ai') "
                    "AND name='sessionKey' AND has_expires=1 AND typeof(expires_utc)='integer' "
                    "AND expires_utc>? LIMIT 1", (now,)).fetchone():
                return "possible-login"
    except sqlite3.Error:
        return None
    return None


def possible_login(profile):
    return any(not folder.is_symlink() and cookie_status(folder / "Cookies") == "possible-login"
               for folder in (profile, profile / "Network"))


def has_profile_data(folder):
    for entry in folder.iterdir():
        if entry.is_symlink():
            return True
        if entry.name in SETTINGS and entry.is_file():
            continue
        if entry.name in CACHES | {"claude-code-sessions"} and entry.is_dir():
            continue
        if entry.name == "Cookies" and cookie_status(entry) == "expired":
            continue
        if entry.name == "Network" and entry.is_dir() and all(
                item.name == "Cookies" and cookie_status(item) == "expired" for item in entry.iterdir()):
            continue
        return True
    return False


def archive(base, folder, label):
    root = base / "desktop-archives"
    if root.is_symlink():
        raise ValueError("Linked Desktop archive")
    root.mkdir(mode=0o700, exist_ok=True)
    slot = Path(tempfile.mkdtemp(prefix=label + "-", dir=root))
    try:
        return folder.rename(slot / "profile")
    except OSError:
        slot.rmdir()
        raise


def merge_preferences(primary, secondary):
    # Only fill missing preference keys. Never combine command lines, grants,
    # identity fields or application databases from two profiles.
    try:
        active, extra = json.loads(primary), json.loads(secondary)
    except ValueError:
        return primary
    if not isinstance(active, dict) or not isinstance(extra, dict):
        return primary
    prefs, other = active.get("preferences", {}), extra.get("preferences")
    if not isinstance(prefs, dict) or not isinstance(other, dict) or other.keys() <= prefs.keys():
        return primary
    active["preferences"] = {**other, **prefs}
    return json.dumps(active, ensure_ascii=False, indent=2).encode()


def preserve_settings(source, target, *, preferences_only=False):
    for name in SETTINGS:
        file, dest = source / name, target / name
        if file.is_symlink() or not file.is_file() or dest.is_symlink():
            continue
        if preferences_only and name != "claude_desktop_config.json":
            continue
        data = file.read_bytes()
        original = None
        if dest.exists():
            if name != "claude_desktop_config.json" or not dest.is_file():
                continue
            original = dest.read_bytes()
            data = merge_preferences(original, data)
            if data == original:
                continue
        elif preferences_only:
            data = merge_preferences(b"{}", data)
            if data == b"{}":
                continue
        # Publish only complete files. A concurrent sync must not be overwritten.
        with tempfile.NamedTemporaryFile(dir=target.parent, delete=False) as tmp:
            try:
                tmp.write(data)
                tmp.flush()
                if original is None:
                    os.link(tmp.name, dest)
                elif dest.read_bytes() == original:
                    os.replace(tmp.name, dest)
                else:
                    raise OSError("Desktop settings changed")
            finally:
                Path(tmp.name).unlink(missing_ok=True)


def remove_empty(folder):
    if not any(folder.iterdir()):
        folder.rmdir()


def settings_in_use(src, dst):
    if not all(not p.is_symlink() and p.is_file() for p in (src, dst)):
        return False
    original, current = src.read_bytes(), dst.read_bytes()
    if original == current:
        return True
    if src.name != "claude_desktop_config.json":
        return False
    try:
        extra, active = json.loads(original), json.loads(current)
    except ValueError:
        return False
    if (not isinstance(extra, dict) or not isinstance(active, dict)
            or extra.keys() - {"preferences"}):
        return False
    prefs, merged = extra.get("preferences", {}), active.get("preferences", {})
    return (isinstance(prefs, dict) and isinstance(merged, dict)
            and all(k in merged and merged[k] == v for k, v in prefs.items()))


def discard_redundant(inactive, active, duplicates):
    # Only after the active profile is in place. Unknown files and conflicting
    # settings may be the only copy of a user's work.
    for name in CACHES:
        path = inactive / name
        if not path.is_symlink() and path.is_dir():
            shutil.rmtree(path)
    for name in SETTINGS:
        src, dst = inactive / name, active / name
        if settings_in_use(src, dst):
            src.unlink()
    parents = set()
    for relative in duplicates:
        entry = inactive / relative
        entry.unlink()
        parents.update(inactive / folder for folder in relative.parents if folder != Path("."))
    for folder in sorted(parents, key=lambda p: len(p.parts), reverse=True):
        remove_empty(folder)
    for folder in (inactive, inactive / "Network"):
        if folder.is_symlink() or not folder.is_dir():
            continue
        if cookie_status(folder / "Cookies") == "expired":
            (folder / "Cookies").unlink()
        if folder != inactive:
            remove_empty(folder)
    remove_empty(inactive)
    remove_empty(inactive.parent)
    remove_empty(inactive.parent.parent)


def migrate(base, config):
    old = base / "data"
    current = base / "home/.config/Claude"
    for folder in (old, current):
        if folder.resolve() != folder or (os.path.lexists(folder) and not folder.is_dir()):
            raise ValueError("Invalid Desktop directory")
    if not old.exists():
        return

    current.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    if not current.exists():
        old.rename(current)
        return
    old_used, current_used = has_profile_data(old), has_profile_data(current)
    both_used = old_used and current_used
    if both_used:
        # Keep the current profile on ties, including two unknown logins.
        # Desktop handles revocation and sign-in during its normal launch.
        use_old = possible_login(old) and not possible_login(current)
    elif old_used or current_used:
        use_old = old_used
    else:
        use_old = (old / "claude-code-sessions").is_dir() and not (current / "claude-code-sessions").is_dir()
    active, other = (old, current) if use_old else (current, old)
    has_sessions = (other / "claude-code-sessions").is_dir()
    preserve_settings(other, active, preferences_only=both_used or has_sessions)
    duplicates = []
    if has_sessions:
        history = runpy.run_path(str(Path(__file__).with_name("desktop-history.py")))
        duplicates = history["merge_profiles"](other, active, config)

    saved = archive(base, other, "current" if use_old else "legacy")
    if use_old:
        # No cross-device copy. After interruption between these renames the
        # complete old profile is still at data/ and the next launch finishes.
        try:
            old.rename(current)
        except OSError:
            if not os.path.lexists(current):
                saved.rename(current)
                saved.parent.rmdir()
            raise
    discard_redundant(saved, current, duplicates)


if __name__ == "__main__":
    try:
        migrate(Path(sys.argv[1]), Path(sys.argv[2]))
    except (ValueError, OSError, RuntimeError):
        raise SystemExit("desktop-profile-unavailable")
