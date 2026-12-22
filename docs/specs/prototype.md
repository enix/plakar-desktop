# Spec — Prototype plakar-desktop

- Statut : brouillon
- Date : 2026-12-22
- Cible : Linux (desktop / laptop), plakar CLI ≥ v1.1.8

## 1. Objectif

Fournir sur une machine desktop/laptop une application légère qui rend l'usage de
[plakar](https://plakar.io) « set and forget » :

- planifier des backups réguliers (type cron) vers des stores plakar déjà configurés ;
- connaître en un coup d'œil l'état du dernier backup via une **icône de tray** et des
  **notifications** ;
- accéder à la navigation / restauration des snapshots via **l'UI web intégrée de plakar**
  (`plakar ui`).

Le prototype valide le concept et l'architecture ; l'UI propre à l'application (gestion de
configuration graphique, navigateur natif) viendra dans une itération ultérieure.

## 2. Principes directeurs

1. **Compatibilité maximale avec la CLI plakar.** Tout ce que fait l'application doit pouvoir
   être fait / inspecté avec la commande `plakar` classique, et inversement.
2. **La configuration plakar de l'utilisateur est la source de vérité.** On utilise la config
   par défaut (`$XDG_CONFIG_HOME/plakar` ou `~/.config/plakar` : `stores.yml`,
   `sources.yml`, policies…). Pas de `-configdir` privé.
3. **Backends génériques.** L'application ne connaît pas les spécificités de s3, sftp, fs… :
   elle référence les stores par leur nom (`@nom`) et s'appuie sur les plugins déjà installés
   par l'utilisateur (`plakar pkg add …`, `plakar login`). La gestion des plugins est hors
   scope du prototype.
4. **Wrapper du binaire `plakar`.** Pas d'embarquement de kloset : l'application exécute le
   binaire `plakar` trouvé dans le `PATH` (ou chemin configuré).
5. **État propre à l'application séparé.** Seuls les jobs, planifications, historique et
   préférences de l'app sont stockés à part, dans `~/.config/plakar-desktop/` et
   `~/.local/state/plakar-desktop/`.

## 3. Périmètre

### Inclus

- Définition de jobs de backup (fichier YAML de l'application).
- Scheduler interne (expressions cron) avec rattrapage des exécutions manquées.
- Exécution des backups via `plakar at @store backup …`.
- Exécution optionnelle de `check`, `prune -policy … -apply` et `maintenance`.
- Historique des exécutions et logs.
- Icône de tray avec état agrégé + menu.
- Notifications desktop (échec, retard, succès optionnel).
- Ouverture de `plakar ui` pour un store depuis le tray.
- Démarrage automatique à l'ouverture de session (XDG autostart).

### Exclus (itérations suivantes)

- UI graphique de configuration (stores, sources, jobs) — la config se fait par la CLI
  plakar et par édition du YAML de l'application.
- Installation / mise à jour de plakar et de ses plugins.
- Gestion des secrets dans le trousseau OS (on utilise ce que la config plakar fournit).
- Restauration native (on passe par `plakar ui`).
- Conditions d'exécution avancées (secteur, réseau mesuré), multi-plateforme macOS/Windows,
  packaging.

## 4. Architecture

Un binaire Go unique `plakar-desktop`, lancé à l'ouverture de session, un seul processus :

```
┌──────────────────────────── plakar-desktop ────────────────────────────┐
│                                                                        │
│  config ──► scheduler ──► runner ──► exec `plakar …` ──► parser        │
│    ▲            │            │                             │           │
│    │            ▼            ▼                             ▼           │
│  reload      state/history (JSON ou SQLite) ◄──────── résultat        │
│                     │                                                  │
│                     ▼                                                  │
│              status aggregator ──► tray (icône + menu)                 │
│                                 └─► notifier (D-Bus notifications)     │
│                                                                        │
│  tray « Parcourir… » ──► uimanager ──► `plakar at @store ui -no-spawn`  │
│                                          └─► xdg-open URL+token        │
└────────────────────────────────────────────────────────────────────────┘
```

Paquets Go proposés :

| Paquet | Rôle |
|---|---|
| `cmd/plakar-desktop` | point d'entrée, flags, sous-commandes (`run`, `status`, `backup-now`) |
| `internal/config` | lecture/validation du YAML de l'app, rechargement |
| `internal/plakarcli` | construction et exécution des commandes plakar, parsing des sorties, mapping des codes de sortie ; lecture seule des YAML plakar pour lister les stores |
| `internal/scheduler` | planification cron, rattrapage, file d'exécution |
| `internal/runner` | séquence d'un job (backup → check → prune → maintenance), verrou par store, annulation |
| `internal/state` | historique des runs, dernier succès par job, logs |
| `internal/status` | calcul de l'état agrégé |
| `internal/tray` | icône StatusNotifierItem + menu |
| `internal/notify` | notifications desktop |
| `internal/uimanager` | cycle de vie des processus `plakar ui` |

Bibliothèques envisagées (à valider en spike) : `fyne.io/systray` (tray SNI/D-Bus),
`github.com/robfig/cron/v3` (parsing cron), `github.com/esiqveland/notify` ou
`github.com/gen2brain/beeep` (notifications), `gopkg.in/yaml.v3`.

## 5. Configuration de l'application

Fichier : `~/.config/plakar-desktop/config.yml`

```yaml
version: 1

plakar:
  binary: plakar            # chemin ou nom dans le PATH
  extra_args: []            # options globales passées à chaque commande (ex: ["-concurrency", "4"])

notifications:
  on_success: false
  on_failure: true
  stale_after: 72h          # alerte si aucun backup réussi depuis cette durée

jobs:
  - name: home
    store: "@mys3"          # nom d'un store défini via `plakar store add`
    paths:
      - ~/Documents
      - ~/Projets
    ignore:                 # transmis en -ignore (syntaxe gitignore)
      - node_modules/
      - .cache/
    ignore_file: ~/.config/plakar-desktop/home.ignore   # optionnel, -ignore-file
    tags: [laptop, home]
    schedule: "0 * * * *"   # cron 5 champs
    catch_up: true          # lancer au démarrage / réveil si une exécution a été manquée
    check: false            # ajoute -check au backup
    retention:              # optionnel
      policy: weekly        # policy plakar (`plakar policy show`)
      schedule: "30 12 * * 0"
```

Règles :

- `store` référence obligatoirement un store existant de la config plakar ; l'app le vérifie
  au chargement (`plakar store show -json` ou lecture de `stores.yml`) et signale une erreur
  sinon.
- Le fichier est rechargé à la demande (menu « Recharger la configuration ») et à la
  détection d'un changement (fsnotify, optionnel).
- Une `source` plakar (`plakar source add`) peut être utilisée à la place de `paths` si
  cela s'avère pertinent lors du spike (question ouverte §12).

## 6. Exécution des commandes plakar

### Commandes utilisées

| Action | Commande |
|---|---|
| Lister les stores | lecture de `stores.yml` / `plakar store show -json` |
| Backup | `plakar at @store backup [-check] [-tag t1,t2] [-ignore p]… [-ignore-file f] <paths…>` |
| Dernier snapshot | `plakar at @store ls -latest` (ou `ls` + parsing) |
| Vérification | `plakar at @store check -latest -fast` |
| Rétention | `plakar at @store prune -policy <p> -apply` puis `plakar at @store maintenance` |
| Navigation / restauration | `plakar at @store ui -no-spawn -addr 127.0.0.1:<port>` |

### Contraintes d'exécution

- Le processus fils est lancé **sans TTY** (stdin fermé, nouvelle session) : si aucune
  passphrase n'est disponible via la config (`passphrase`, `passphrase_cmd`) ou
  l'environnement, plakar échoue au lieu de bloquer sur un prompt. Le cas est remonté comme
  « passphrase indisponible » (code 77).
- L'environnement de l'utilisateur est transmis tel quel (permet `PLAKAR_PASSPHRASE`,
  variables AWS, etc.).
- stdout/stderr sont capturés intégralement dans un fichier de log par run.
- Sans TTY, plakar utilise son rendu texte (`-json` n'est actif qu'en terminal) : le parser
  extrait l'ID du snapshot, la durée, les volumes et les erreurs par chemin
  (`KO ✗ path: err`). Le **code de sortie fait foi** pour le statut ; le parsing n'est
  qu'informatif.
- Un seul run à la fois par store (verrou en mémoire) ; un run planifié pendant un run en
  cours du même store est mis en file (pas de doublon).
- Annulation : SIGINT au processus, puis SIGKILL après délai.

### Mapping des codes de sortie

| Code | Signification plakar | Statut app | Message utilisateur |
|---|---|---|---|
| 0 | OK | success (warning si erreurs de chemin parsées) | « Backup réussi » |
| 1 | erreur générale | failure | « Échec du backup » + dernière ligne d'erreur |
| 64 | usage | failure | « Configuration du job invalide » |
| 65 | données / intégrité | failure | « Vérification d'intégrité échouée » |
| 66 | store inaccessible | failure | « Store injoignable » |
| 77 | passphrase / keyfile | failure | « Passphrase manquante ou incorrecte » |
| 78 | version de store incompatible | failure | « Version du store incompatible avec ce plakar » |

## 7. Scheduler

- Chaque job a une expression cron (heure locale).
- `state` conserve pour chaque job la date de la dernière exécution planifiée et du dernier
  succès.
- **Rattrapage** : au démarrage et à la sortie de veille (signal logind
  `PrepareForSleep` via D-Bus, ou détection d'un saut d'horloge en fallback), si
  `catch_up: true` et qu'une occurrence prévue a été manquée, le job est lancé une fois
  (pas une fois par occurrence manquée), après un délai de grâce de 2 min.
- Menu « Pause » : 1 h / jusqu'à demain / indéfiniment ; les jobs ignorés pendant la pause
  sont rattrapés à la reprise si `catch_up`.
- « Sauvegarder maintenant » lance tous les jobs (ou un job choisi) immédiatement.

## 8. État et historique

Répertoire : `~/.local/state/plakar-desktop/`

- `history.db` (SQLite) ou `history.jsonl` pour le prototype : un enregistrement par run
  `{id, job, store, kind (backup|check|prune|maintenance), trigger (schedule|catchup|manual),
  start, end, exit_code, status, snapshot_id, bytes_in, bytes_out, path_errors, log_file}`.
- `logs/<run-id>.log` : sortie brute de plakar ; rotation (garder N=50 runs / 30 jours).
- Au démarrage, si l'historique est vide pour un job, le dernier snapshot connu est obtenu via
  `plakar at @store ls -latest` (filtré par tags du job) pour initialiser l'état — permet
  de prendre en compte des backups faits en CLI.

## 9. Statut, tray et notifications

### États par job

| État | Condition |
|---|---|
| `running` | un run est en cours |
| `failure` | dernier run en échec |
| `stale` | dernier succès plus ancien que `stale_after` |
| `warning` | dernier run OK mais avec erreurs de chemin |
| `ok` | dernier run OK |
| `unknown` | jamais exécuté |
| `paused` | scheduler en pause |

L'icône du tray reflète l'état le plus grave (ordre : failure > stale > warning > running >
paused > ok > unknown), `running` étant superposé (icône animée ou badge).

### Menu du tray

```
● Dernier backup : il y a 2 h (home → @mys3)
─────────────
Sauvegarder maintenant        ▸ Tous / home / …
Pause                         ▸ 1 h / Jusqu'à demain / Reprendre
Parcourir les snapshots       ▸ @mys3 / @nas …
─────────────
Jobs                          ▸ home : OK il y a 2 h — prochain 14:00
Dernier log                   (ouvre le fichier dans l'éditeur par défaut)
Recharger la configuration
Ouvrir le dossier de configuration
─────────────
Quitter
```

### Notifications

- Échec d'un run : toujours (titre = job, corps = message §6, action « Voir le log »).
- Passage en `stale` : une fois par période, rappel toutes les 24 h.
- Succès : si `notifications.on_success`.
- Retour à la normale après un échec : notification « Backup rétabli ».

## 10. Intégration de `plakar ui`

- Depuis le menu « Parcourir les snapshots », l'app démarre (ou réutilise) un processus
  `plakar at @store ui -no-spawn -addr 127.0.0.1:<port libre>`.
- L'URL complète avec `plakar_token` est lue sur la sortie du processus puis ouverte via
  `xdg-open`.
- Un processus par store, arrêté à la fermeture de l'app ou après inactivité
  (`POST /api/quit` ou signal).
- Cette UI permet de parcourir les snapshots, prévisualiser et télécharger fichiers /
  dossiers ; elle constitue la fonction « restauration » du prototype.

## 11. Démarrage et CLI de l'application

- `plakar-desktop run` : démarre tray + scheduler (commande par défaut).
- `plakar-desktop status` : affiche l'état des jobs (texte / `-json`) — utile pour debug et
  scripts.
- `plakar-desktop backup-now [job]` : demande un backup à l'instance en cours (socket Unix
  dans `$XDG_RUNTIME_DIR/plakar-desktop.sock`) ; une seule instance autorisée.
- `plakar-desktop install-autostart` : écrit `~/.config/autostart/plakar-desktop.desktop`.

## 12. Plan de réalisation

| Étape | Contenu | Critère de fin |
|---|---|---|
| 0. Spikes | tray SNI sous GNOME (extension AppIndicator) et KDE ; notifications D-Bus ; parsing de la sortie texte de `backup`/`ls` sur plakar 1.1.8 ; comportement sans TTY quand la passphrase manque | notes ajoutées à cette spec |
| 1. Squelette | module Go, `config`, `plakarcli` (exec + exit codes), commande `backup-now` en mode one-shot | un backup lancé depuis l'app apparaît dans `plakar ls` |
| 2. Scheduler + état | cron, rattrapage, historique, logs | backups horaires fiables, rattrapage après veille |
| 3. Tray + notifications | icône d'état, menu, notifications | état visible, notification sur échec |
| 4. plakar ui | uimanager, ouverture navigateur | navigation des snapshots depuis le tray |
| 5. Rétention + finitions | prune/maintenance planifiés, pause, autostart, `status` | prototype utilisable au quotidien |

## 13. Questions ouvertes

1. Jobs basés sur `paths` (config app) ou sur les `sources` plakar (`plakar source add`) ?
   Les sources maximisent la compatibilité CLI mais leur usage dans `backup` est à vérifier.
2. Identification des snapshots d'un job : tags dédiés (`-tag plakar-desktop:home`) ou
   `-job home` / `-name` (plus propre, à vérifier dans `ls`/`prune -group-by`).
3. Format de l'historique : JSONL suffit-il pour le prototype ou SQLite d'emblée ?
4. Faut-il exposer les options du store (édition générique clé=valeur via
   `plakar store set`) dès le prototype ?
5. Comportement si `plakar` n'est pas trouvé ou version < 1.1.8 : erreur bloquante ou mode
   dégradé ?
