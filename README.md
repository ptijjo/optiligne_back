# Optiligne — Backend API

Optiligne est une application d'aide au guidage destinée au transport routier de voyageurs.

Le backend assure la gestion des données de transport, des itinéraires, des sessions de guidage et de l'administration des réseaux.

## Stack technique

- Go 1.26.10 minimum
- Gin Gonic
- GORM
- PostgreSQL
- PostGIS
- GTFS
- OSRM
- WebSocket
- Docker

## Architecture

Le projet repose sur une architecture monolithique modulaire avec séparation des responsabilités.

```text
optiligne_back/
├── cmd/
│   ├── api/
│   ├── importer/
│   ├── seed/
│   └── shapefix/
├── config/
├── internal/
│   ├── admin/
│   ├── app/
│   ├── auth/
│   ├── catalog/
│   ├── database/
│   ├── geo/
│   ├── gtfs/
│   ├── guidance/
│   ├── importer/
│   ├── models/
│   ├── scope/
│   ├── seed/
│   └── ws/
├── migrations/
├── pkg/
├── data/
├── GTFS/
├── docker/
└── test/
```

## Installation

### Prérequis

- Go 1.26.10 minimum (Go 1.26.12 recommandé)
- PostgreSQL avec PostGIS
- Git
- Docker pour le déploiement conteneurisé

### Cloner le projet

```bash
git clone https://github.com/ptijjo/optiligne_back.git
cd optiligne_back
go mod download
```

### Configuration

Créer un fichier `.env` à partir de `.env.example`.

Sous PowerShell :

```powershell
Copy-Item .env.example .env
```

Configurer la connexion PostgreSQL, les secrets JWT et les paramètres nécessaires au guidage.

Ne jamais versionner le fichier `.env`.

## Authentification et sécurité

L'authentification des administrateurs repose sur des JWT signés avec HS256.

| Paramètre | Valeur |
|---|---|
| Durée de vie de l'access token | 15 minutes |
| Durée de vie du refresh token | 7 jours |
| Taille minimale des secrets | 32 octets |
| Secrets access et refresh | Distincts |
| Hachage des mots de passe | bcrypt |
| Stockage des refresh tokens | Empreinte du token |
| Secrets de secours | Interdits |

### Variables JWT

Les variables suivantes sont obligatoires pour démarrer l'API :

```dotenv
JWT_ACCESS_SECRET=
JWT_REFRESH_SECRET=
```

Chaque secret doit être généré à partir d'une source cryptographiquement aléatoire.

Sous PowerShell 7 :

```powershell
[Convert]::ToBase64String(
    [System.Security.Cryptography.RandomNumberGenerator]::GetBytes(32)
)
```

Exécuter cette commande indépendamment pour chaque secret.

Une configuration JWT invalide entraîne un refus de démarrage de l'API avant la connexion à la base de données.

Le constructeur du service d'authentification vérifie également la validité de cette configuration.

La modification des secrets existants invalide les tokens signés avec les anciennes clés.

## Démarrage

### API

```bash
go run ./cmd/api
```

### Importation des données GTFS

```bash
go run ./cmd/importer
```

### Création du compte administrateur

```bash
go run ./cmd/seed
```

Le seeder est indépendant du service d'authentification et ne nécessite pas de secrets JWT.

Il crée le compte administrateur s'il n'existe pas et complète les informations opérateur et dépôt manquantes.

## Tests et qualité du code

Le développement suit la méthode TDD :

1. RED — Écrire un test en échec.
2. GREEN — Implémenter le comportement attendu.
3. REFACTOR — Améliorer le code sans modifier son comportement.

### Exécuter les tests

```bash
go test ./... -count=1
```

### Analyse statique

```bash
go vet ./...
```

### Couverture des tests

```bash
go test ./... -count=1 "-coverprofile=coverage.out" "-covermode=atomic"
go tool cover "-func=coverage.out"
```

### Objectif de qualité

- Couverture globale cible : 80 % minimum.
- Tests de non-régression.
- Séparation des responsabilités.
- Validation explicite des configurations.
- Gestion systématique des erreurs.
- Aucun secret dans le code source.
- Commits atomiques après validation.

## Déploiement

Le backend dispose d'un Dockerfile permettant son déploiement conteneurisé, notamment avec Coolify.

Configuration Docker :

- Image de compilation : `golang:1.26.12-alpine`.
- Image d'exécution : `alpine:3.21`.
- Architecture cible : Linux AMD64.
- Compilation avec `CGO_ENABLED=0`.
- Toolchain locale imposée avec `GOTOOLCHAIN=local`.
- Exécution avec un utilisateur non-root (`app`).

En production :

- Configurer les variables d'environnement nécessaires.
- Utiliser des secrets JWT robustes et distincts.
- Configurer les origines CORS et WebSocket autorisées.
- Protéger l'accès à PostgreSQL.
- Monter le volume contenant les données GTFS.
- Utiliser HTTPS.

## État du projet

Le projet fait l'objet d'améliorations progressives concernant la sécurité, la fiabilité des données, les performances et la couverture des tests.