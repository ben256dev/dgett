# dgett

## Permissions and Setup

Create the dgett-users group and add your user:

```bash
sudo groupadd --system dgett-users
sudo usermod -aG dgett-users $USER
newgrp dgett-users
```

Create the dgett user for all deployed apps:

```bash
sudo useradd --system --no-create-home --shell /usr/sbin/nologin dgett
sudo mkdir -p /var/lib/dgett/home
sudo chown dgett:dgett /var/lib/dgett/home
sudo mkdir -p -m 750 /var/lib/dgett/data
sudo chown root:dgett /var/lib/dgett/data
sudo usermod -aG dgett caddy
grep -qxF 'import /etc/caddy/dgett/*.caddy' /etc/caddy/Caddyfile || echo 'import /etc/caddy/dgett/*.caddy' | sudo tee -a /etc/caddy/Caddyfile
```

dgett requires a single bare git repo:

```bash
sudo git -c init.defaultBranch=main init --bare --shared=group /var/lib/dgett/repo.git
sudo chgrp -R dgett-users /var/lib/dgett/repo.git
sudo chmod -R g+rwX /var/lib/dgett/repo.git
sudo git config --system --add safe.directory /var/lib/dgett/repo.git
```

## Install dgett as systemd service

```bash
git clone git@github.com:ben256dev/dgett.git && cd dgett
go build -o dgett .
sudo install -m 755 dgett /usr/local/bin/dgett
sudo cp dgett.service /etc/systemd/system/dgett.service
sudo systemctl daemon-reload
sudo systemctl enable --now dgett
```

Verify it is running:

```bash
systemctl status dgett
journalctl -u dgett -f
```

## Update existing dgett installation

Rebuild the client:

```bash
go build -o dgett . && \
sudo install -m 755 dgett /usr/local/bin/dgett
```

Also update the daemon:

```bash
go build -o dgett . && \
sudo install -m 755 dgett /usr/local/bin/dgett && \
sudo systemctl restart dgett && \
until [ -S /run/dgett/dgett.sock ]; do sleep 0.2; done
```

## Caddy

If Firefox complains that your site is risky, you may need to add Caddy's root certificate to Firefox's store and restart Firefox:

```bash
sudo cp /var/lib/caddy/.local/share/caddy/pki/authorities/local/root.crt ~/caddy-root.crt && sudo chown $USER ~/caddy-root.crt
for d in ~/.mozilla/firefox/*.default* ~/.config/mozilla/firefox/*.default*; do [ -f "$d/cert9.db" ] && certutil -A -n "Caddy Local CA" -t "C,," -i ~/caddy-root.crt -d sql:"$d"; done
```

## Options

An app can offer actions of its own. Each is a command in its `.dgett`:

```toml
[options.backup]
about = "the database as SQL"
args = "[table]"                 # shown in the list
run = 'exec ./app backup "$@"'   # "$1", "$2"... are the arguments
```

```bash
dgett opt                              # what every app offers
dgett opt myapp                        # what one app offers
dgett 256 opt myapp backup > dump.sql  # run one on a remote, over ssh
```

`dgett ls` names them in the `opt` column. An option runs in the folder of the running deployment, as the same user and
with the same variables as the app, so it can use `$DGETT_DATA` or ask the app through `$DGETT_SOCKET`. Its output, errors
and exit code are passed on as they are; it gets no input. Whoever may use dgett may run them, there is no other check.
With more than one deployment of an app, name the branch: `dgett opt myapp:dev backup`.
The start of its host works too: `dgett opt dog` finds `dog.example.com`, whose app name is `dog-example`.

## Submodules

Deploys include checked-out submodules as plain files. Ignored files inside them (like `node_modules`) are left out.
An uninitialized submodule deploys as an empty directory, with a warning.
