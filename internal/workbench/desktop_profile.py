"""Resolve one stopped Desktop's profile under the launch lock."""
import json
import os
from pathlib import Path
import sys
import tempfile


# Older Desktop versions wrote these files to the default directory even
# when the Electron profile lived elsewhere. Unknown files may be user data.
SETTINGS = {"claude_desktop_config.json", "os-entry-points.json"}


def has_profile_data(folder):
    for entry in folder.iterdir():
        if entry.is_symlink():
            return True
        if entry.name in SETTINGS and entry.is_file():
            continue
        if entry.name in {"logs", "Crashpad", "Cache", "Code Cache", "GPUCache"} and entry.is_dir():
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


def migrate(base, choice):
    old = base / "data"
    current = base / "home/.config/Claude"
    for folder in (old, current):
        if folder.resolve() != folder or (os.path.lexists(folder) and not folder.is_dir()):
            raise ValueError("Invalid Desktop directory")
    if not old.exists():
        return

    current.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    backup = None
    if current.exists():
        old_used = has_profile_data(old)
        both_used = old_used and has_profile_data(current)
        if both_used and choice not in ("current", "legacy"):
            raise SystemExit("desktop-profile-choice")
        if not old_used or (both_used and choice == "current"):
            preserve_settings(old, current, preferences_only=both_used)
            archive(base, old, "legacy")
            return
        preserve_settings(current, old, preferences_only=both_used)
        backup = archive(base, current, "current")

    # No cross-device copy. After interruption between these renames the
    # complete old profile is still at data/ and the next launch finishes.
    try:
        old.rename(current)
    except OSError:
        if backup and not os.path.lexists(current):
            backup.rename(current)
            backup.parent.rmdir()
        raise


if __name__ == "__main__":
    try:
        migrate(Path(sys.argv[1]), sys.argv[2])
    except (ValueError, OSError, RuntimeError):
        raise SystemExit("desktop-profile-unavailable")
