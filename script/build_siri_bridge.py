"""Build the bridge and report SwiftPM's product directory to both callers."""
import os
from pathlib import Path
import subprocess
import sys


def swift_tools(developer, sdk, cache):
    # Xcode supplies its own platform layout. Standalone CLT can retain old
    # SDK stubs that Swift Build scans even when passed an explicit --sdk.
    if developer.name != "CommandLineTools" or sdk.parent != developer / "SDKs":
        return developer
    if not (sdk / "SDKSettings.plist").is_file():
        raise ValueError(f"selected SDK has no SDKSettings.plist: {sdk}")
    view = cache / sdk.name / "CommandLineTools"
    # Supply both CLT and platform-relative library paths for the linker.
    for name, target in (("usr", developer / "usr"), ("Library", developer / "Library"),
                         ("Developer/usr", developer / "usr"), ("Developer/Library", developer / "Library"),
                         ("SDKs/MacOSX.sdk", sdk), ("SDKs/" + sdk.name, sdk)):
        link = view / name
        link.parent.mkdir(parents=True, exist_ok=True)
        try:
            link.symlink_to(target, target_is_directory=True)
        except FileExistsError:
            if not link.is_symlink() or link.resolve() != target:
                raise ValueError(f"unexpected developer tool link: {link}")
    return view


def build(package):
    developer = Path(subprocess.check_output(["/usr/bin/xcode-select", "-p"], text=True).strip())
    sdk = Path(subprocess.check_output(["/usr/bin/xcrun", "--sdk", "macosx", "--show-sdk-path"],
                                       text=True).strip()).resolve()
    tools = swift_tools(developer, sdk, package / ".build" / "tools")
    env = dict(os.environ, DEVELOPER_DIR=str(tools))
    command = ["/usr/bin/xcrun", "swift", "build", "--package-path", str(package), "-c", "release"]
    subprocess.run(command + ["--product", "SiriGlassBridge"], env=env, stdout=sys.stderr, check=True)
    return subprocess.check_output(command + ["--show-bin-path"], env=env, text=True).strip()


if __name__ == "__main__":
    try:
        print(build(Path(sys.argv[1])))
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
