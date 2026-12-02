# SyncDoc pour Windows

Client de synchronisation pour [sync-doc-server](../sync-doc-server). C'est un **unique `SyncDoc.exe` d'environ 10 Mo**,
sans installation ni runtime à ajouter. Il vit dans la zone de notification et garde un dossier
(par défaut `%USERPROFILE%\SyncDoc`) synchronisé dans les deux sens.

## Utilisation

1. Lancez `SyncDoc.exe`. La fenêtre de paramètres s'ouvre au premier démarrage.
2. Saisissez l'adresse du serveur, l'utilisateur et le mot de passe, puis choisissez le dossier → **Enregistrer**.
3. C'est tout. L'icône nuage indique l'état :

| Icône | État |
|---|---|
| nuage bleu | à jour |
| nuage bleu + point vert | synchronisation en cours |
| nuage gris | en pause |
| nuage gris + point orange | serveur injoignable (nouvel essai automatique) |
| point rouge | erreur, ou reconnexion nécessaire |

- **Clic gauche** : ouvre le dossier synchronisé.
- **Clic droit** : synchroniser maintenant, pause, ouvrir l'interface web, paramètres, journal, quitter.
- Une notification signale chaque conflit.

Pour copier l'application, il suffit de mettre `SyncDoc.exe` où vous voulez, par exemple
`%LOCALAPPDATA%\Programs\SyncDoc\`. La case « Lancer SyncDoc à l'ouverture de session » ajoute une entrée dans
`HKCU\…\Run`, sans droits administrateur.

## Fonctionnement

- **Changements locaux** : Windows signale toute modification dans le dossier (`FindFirstChangeNotification`,
  récursif). SyncDoc attend 1,5 s sans nouvelle activité, puis rescanne. Un fichier dont la taille et la date
  n'ont pas changé n'est pas relu, donc un scan de dizaines de milliers de fichiers ne prend que quelques
  centaines de millisecondes.
- **Changements distants** : SyncDoc garde une requête de long-polling ouverte sur le serveur. Les modifications faites
  ailleurs arrivent en une à deux secondes, sans interroger le serveur en boucle.
- **Conflits** : si un fichier a été modifié ici et ailleurs, rien n'est perdu. La version locale est renommée
  `nom (conflit PC 2026-11-29 14h35).ext` et envoyée à son tour.
- **Sécurité** :
  - Les fichiers en cours d'écriture (modifiés il y a moins de 2 s) sont reportés au cycle suivant.
  - Les fichiers temporaires d'Office ou du navigateur (`~$*`, `*.tmp`, `*.crdownload`…) et `Thumbs.db`/`desktop.ini` sont ignorés.
  - Les téléchargements passent par un fichier temporaire, puis sont renommés de façon atomique.
  - Si le dossier local devient vide (disque débranché, par exemple), SyncDoc **refuse** de supprimer les fichiers du serveur.
  - Côté serveur, les fichiers supprimés ou écrasés restent 30 jours dans la corbeille.
- **Déplacements** : quand un fichier déplacé existe déjà localement avec le même contenu, il est copié sur place
  au lieu d'être retéléchargé.
- **Dossiers en lecture seule** (droits donnés sur le serveur) : ils sont synchronisés normalement, mais rien n'y est envoyé.
  - Une modification locale est gardée sous forme de copie `(conflit …)`, puis l'original est restauré.
  - Une suppression locale est annulée.
  - Un nouveau fichier reste uniquement local.

  L'état l'indique : « À jour · N modification(s) non envoyée(s) : dossier en lecture seule ». Si un accès est
  retiré, les fichiers concernés disparaissent de l'appareil, sauf ceux modifiés localement.
- **Photos et vidéos** : elles s'ouvrent depuis l'Explorateur avec la visionneuse de Windows. La visionneuse intégrée
  de SyncDoc est dans l'interface web (menu **Ouvrir l'interface web**).
- **Jeton** : il est chiffré avec DPAPI (lisible seulement par votre compte Windows) dans `%APPDATA%\SyncDoc\config.json`.
  L'état de synchronisation est dans `state.json` et le journal dans `syncdoc.log`.

## Compilation

Avec Go ≥ 1.26 installé :

```powershell
.\build.ps1            # → dist\SyncDoc.exe
```

Sans Go, Docker suffit :

```sh
./build.sh             # lance la compilation dans golang:1.26-alpine
```

## Tests

Le moteur de synchronisation (`internal/engine`) est indépendant de Windows. Ses tests d'intégration tournent contre
un vrai serveur, avec un compte administrateur :

- deux clients : création, modification, conflit, déplacement, suppression et garde-fou anti-suppression massive ;
- un dossier partagé en lecture seule, puis en écriture, puis retiré.

```sh
docker run -d --name sdtest -p 18080:8080 -e SYNCDOC_ADMIN_USER=admin -e SYNCDOC_ADMIN_PASSWORD=password123 syncdoc-server
SYNCDOC_TEST_URL=http://localhost:18080 SYNCDOC_TEST_USER=admin SYNCDOC_TEST_PASSWORD=password123 go test ./internal/engine -v
```

## Structure

```
main.go               icône de notification, menu, cycle de vie du moteur
settings.go           fenêtre de paramètres (Win32 natif via lxn/walk)
config.go             configuration, chiffrement DPAPI, démarrage automatique
internal/engine/      synchronisation bidirectionnelle + client API (portable)
internal/icon/        icônes dessinées en code (aucune image embarquée)
tools/genicon/        génère l'icône de l'exe
```
