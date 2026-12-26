# Optiligne — Backend API

Optiligne est une application d'aide au guidage destinée au transport routier de voyageurs.

Le backend assure la gestion des données de transport, des itinéraires, des sessions de guidage et de l'administration des réseaux.

## Stack technique

- Go 1.26.10 minimum
- Gin Gonic
- golang-jwt/jwt/v5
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

Cette commande est réservée à une première installation.
Ne pas l'exécuter si un fichier .env existe déjà.

```powershell
Copy-Item .env.example .env
```

Configurer la connexion PostgreSQL, les secrets JWT et les paramètres nécessaires au guidage.

Ne jamais versionner le fichier `.env`.

## Authentification et sécurité

L'authentification des administrateurs repose sur des JWT signés
avec HS256, en utilisant la bibliothèque golang-jwt/jwt/v5.

| Paramètre | Valeur |
|---|---|
| Bibliothèque JWT | golang-jwt/jwt/v5 |
| Algorithme autorisé | HS256 uniquement |
| Durée de vie de l'access token | 15 minutes |
| Durée de vie du refresh token | 7 jours |
| Taille minimale des secrets | 32 octets |
| Secrets access et refresh | Distincts |
| Hachage des mots de passe | bcrypt |
| Stockage des refresh tokens | Empreinte SHA-256 du token |
| Secrets de secours | Interdits |
| Tolérance temporelle | Aucune |
| Validation des claims | Obligatoire |

### Validation des JWT

Chaque token fait l'objet des vérifications suivantes :

- Algorithme de signature HS256 exclusivement.
- Vérification cryptographique de la signature.
- Présence et validité des claims obligatoires.
- Vérification de l'expiration.
- Vérification de la date d'émission.
- Vérification de la date d'activation lorsqu'elle est renseignée.
- Vérification du type de token attendu par le service.

| Claim | Obligatoire | Règle |
|---|---|---|
| sub | Oui | Identifiant non vide |
| jti | Oui | Identifiant du token non vide |
| typ | Oui | access ou refresh exclusivement |
| iat | Oui | Strictement positif et non futur |
| exp | Oui | Strictement supérieur à iat et à l'heure actuelle |
| nbf | Non | Date d'activation respectée si non nulle |

Un token est considéré comme expiré dès l'instant exact
de son expiration.

Les tokens invalides sont rejetés sans retourner de claims
partiellement validés.

### Isolation des tokens

Les access tokens et refresh tokens utilisent des secrets
cryptographiques distincts.

Le service vérifie également le type attendu du token,
indépendamment de la validité de sa signature.

Un refresh token ne peut pas être utilisé comme access token.
Un access token ne peut pas être utilisé pour renouveler une session.

### Gestion du temps

Le service d'authentification dispose d'une horloge injectable
utilisée pour l'émission et la validation des tokens.

Cette approche permet de tester les frontières temporelles
de manière déterministe, sans attente artificielle.

Les tests couvrent notamment :

- L'instant d'émission.
- L'instant précédant l'expiration.
- L'instant exact d'expiration.
- L'instant suivant l'expiration.
- Les dates d'émission futures.
- Les dates d'activation futures.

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

### Limites actuelles et améliorations prévues

Les protections suivantes font partie de la feuille de route
et ne doivent pas être considérées comme entièrement implémentées :

- Rotation transactionnelle et atomique des refresh tokens.
- Protection contre les rotations concurrentes d'un même token.
- Vérification de la cohérence entre le sujet du refresh token
  et son propriétaire enregistré en base de données.
- Renforcement des autorisations par opérateur et dépôt.
- Sécurisation des sessions de guidage.

La rotation actuelle renouvelle la durée de vie du refresh token.
Aucune expiration absolue de session n'est actuellement imposée.

La validation JWT ne remplace pas les contrôles d'autorisation
métier sur les ressources protégées.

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

### Audit des dépendances

Installer govulncheck si nécessaire :

```bash
go install golang.org/x/vuln/cmd/govulncheck@latest
```

Exécuter l'audit :

```bash
govulncheck ./...
```

Vérifier également l'intégrité des modules :

```bash
go mod verify
```

L'audit doit être réalisé régulièrement et après chaque
mise à jour importante des dépendances.

Les environnements Windows et Linux AMD64 sont pris en compte
dans la validation des dépendances.

Un audit sans vulnérabilité détectée ne garantit pas
l'absence totale de failles de sécurité.

govulncheck ne couvre pas les vulnérabilités des paquets
système de l'image Docker.

### Tests de sécurité JWT

```bash
go test ./internal/auth -run "^(TestHS256_|TestClaims_)" -v -count=1
```

### Vérification de la stabilité des tests

```bash
go test ./internal/auth -count=20 -shuffle=on
```

Les tests JWT utilisent une horloge déterministe afin de limiter
les comportements intermittents liés au temps système.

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

### Environnement de compilation

| Composant | Configuration |
|---|---|
| Image de compilation | golang:1.26.12-alpine |
| Image d'exécution | alpine:3.21 |
| Architecture cible | Linux AMD64 |
| CGO | Désactivé |
| Utilisateur d'exécution | Non-root |
| GOTOOLCHAIN | local |

La variable GOTOOLCHAIN=local interdit le téléchargement
automatique d'une autre toolchain Go pendant la compilation.

Toute augmentation de la version minimale de Go dans go.mod
doit être accompagnée d'une vérification de la compatibilité
du Dockerfile.

### Construction locale

```bash
docker build --pull -t optiligne-back:local .
```

### Vérification de l'image

```bash
docker run --rm --entrypoint /bin/sh optiligne-back:local -c "ls -lh /app/api /app/importer && id"
```

Cette vérification ne déclenche ni l'importation GTFS
ni le démarrage de l'API.

La validation complète du conteneur nécessite une instance
PostgreSQL/PostGIS et les données GTFS adaptées.

En production :

- Configurer les variables d'environnement nécessaires.
- Utiliser des secrets JWT robustes et distincts.
- Configurer les origines CORS et WebSocket autorisées.
- Protéger l'accès à PostgreSQL.
- Monter le volume contenant les données GTFS.
- Utiliser HTTPS.

## État du projet

Le projet fait l'objet d'améliorations progressives concernant la sécurité, la fiabilité des données, les performances et la couverture des tests.