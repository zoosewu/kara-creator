#!/bin/sh
# NAS container 的入口：
#   - PUID / PGID：用這個身分執行，寫出的檔案擁有者才對得上 NAS 的使用者（SMB 那邊改得動）。沒設就用 root
#     （Mac 的 OrbStack 寫進 bind mount 的檔案本來就屬於 Mac 的使用者）
#   - /ssh：資料備份 push 用的 SSH 金鑰（唯讀掛載）。複製到 $HOME/.ssh、權限改成 600，ssh 才肯用
set -e

# ssh 不看 $HOME：金鑰、設定、known_hosts 都到系統帳號的家目錄找（root 是 /root，PUID 的帳號可能根本不存在），
# 所以另外寫一份用絕對路徑的設定，git 透過 GIT_SSH_COMMAND 指定用它（不管用哪個身分執行都一樣）
if [ -d /ssh ] && [ "$(ls -A /ssh 2>/dev/null)" ]; then
  dir="$HOME/.ssh"
  mkdir -p "$dir"
  cp -R /ssh/. "$dir/"
  chmod 700 "$dir"
  find "$dir" -type f -exec chmod 600 {} +
  conf="$dir/kara_config"
  {
    [ -f "$dir/config" ] && echo "Include $dir/config"
    echo "Host *"
    echo "  UserKnownHostsFile $dir/known_hosts"
    echo "  StrictHostKeyChecking accept-new" # 第一次連線自動記下主機金鑰（之後主機金鑰變了照樣會拒絕）
    for key in "$dir"/id_*; do
      case "$key" in *.pub | *"id_*") ;; *) echo "  IdentityFile $key" ;; esac
    done
  } >"$conf"
  export GIT_SSH_COMMAND="ssh -F $conf"
fi

if [ -n "$PUID" ] && [ "$(id -u)" = 0 ]; then
  PGID=${PGID:-$PUID}
  # ssh 需要系統裡有這個 uid 的帳號（沒有就報 No user exists for uid）
  getent passwd "$PUID" >/dev/null || echo "kara:x:$PUID:$PGID:kara:$HOME:/bin/sh" >>/etc/passwd
  # yt-dlp 每天自己更新，放工具的資料夾要寫得進去
  chown -R "$PUID:$PGID" "$HOME" "$KARA_TOOLS"
  if ! setpriv --reuid="$PUID" --regid="$PGID" --clear-groups test -w "$KARA_LIBRARY"; then
    echo "uid $PUID / gid $PGID 不能寫入曲庫 $KARA_LIBRARY（擁有者：$(stat -c %u:%g "$KARA_LIBRARY")）。" >&2
    echo "請把 PUID / PGID 設成曲庫資料夾的擁有者（在 NAS 上用 id 或 ls -ln 查）。" >&2
    exit 1
  fi
  exec setpriv --reuid="$PUID" --regid="$PGID" --clear-groups --inh-caps=-all kara-nas "$@"
fi
exec kara-nas "$@"
