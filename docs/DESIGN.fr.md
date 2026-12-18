# smokestack — notes de conception (version française)

> La version de référence, plus complète et à jour, est en anglais :
> [DESIGN.md](DESIGN.md).

Supervision de latence type SmokePing : sonde ICMP/TCP, agrégats à
percentiles fusionnables, archive brute sur S3 ou en local avec rotation
par capacité, interface publique avec zoom.

Un seul binaire, une seule dépendance (`modernc.org/sqlite`, pure Go, sans
cgo). Le front est compilé dans l'exécutable : le processus ne sert aucun
fichier depuis le disque, donc la base SQLite n'est atteignable par aucune
URL, quelle que soit la configuration du reverse proxy.

## Installation

Guide complet en anglais : **[DEPLOY.md](../DEPLOY.md)** (installation, HTTPS,
mises à jour, publication des versions, sauvegardes, dépannage).

En une commande, depuis un paquet publié :

```bash
sudo sh install.sh --package smokestack-0.2.1-linux-amd64.zip --admin-email noc@exemple.fr
```

Le script vérifie le paquet, crée l'utilisateur système, installe le service
systemd durci, crée le compte master et affiche son mot de passe. Relancé sur
un serveur déjà installé, il met à jour en conservant configuration et données.

Depuis les sources (Go 1.22) :

```bash
go mod tidy                 # une fois, puis commiter go.sum
make build                  # binaire statique dans dist/
sudo ./install.sh --package dist/smokestack
```

Essai en premier plan, sans installation :

```bash
make build
./dist/smokestack -config ./config.json -listen 127.0.0.1:8080
# le code d'installation du compte master s'affiche dans le journal
```

## Étalement des mesures

Le décalage de départ de chaque cible vient d'un hachage de son identifiant :
les passes sont réparties dans l'intervalle et restent stables d'un
redémarrage à l'autre. Chaque passe part en plus avec un délai aléatoire
(jusqu'à 950 ms, au plus un dixième de l'intervalle), pour que deux cibles
tombant sur la même seconde ne partent pas ensemble.

## Cibles privées

Chaque cible est publique ou privée. Une cible privée est mesurée, stockée et
tracée comme les autres, mais elle est exclue de toutes les routes publiques :
arbre, vue d'ensemble, séries, graphes, flux temps réel et traceroutes. Le
contrôle accepte le jeton d'API, une clé d'API ou une session du back-office.
La liste des cibles publiques est mise en cache et reconstruite à chaque
modification, donc une bascule prend effet immédiatement. Un flux temps réel
ouvert par un appelant authentifié revérifie son accès toutes les 5 secondes,
et retombe sur les cibles publiques dès que la clé est révoquée ou la session
fermée.

## Contact sans adresse publique

Les pages publiques portent un formulaire plutôt que l'adresse de
l'opérateur. Les messages sont stockés sur l'instance et lus dans le
back-office ; l'opérateur répond depuis son propre client de messagerie, donc
l'instance n'envoie jamais de courriel pour un visiteur et ne peut pas servir
de relais. L'adresse de notification, et l'adresse générale si l'opérateur la
garde privée, sont retirées de la réponse publique de `/api/v1/site`.

## Conteneurs

Le service détecte qu'il tourne dans un conteneur, et s'il partage la pile
réseau de l'hôte. Il le signale dans le journal et dans le back-office plutôt
que de le laisser à la documentation : derrière le pont Docker, une partie de
ce qui est mesuré est la traduction d'adresses. L'image existe pour les tests
et pour ceux qui n'utilisent que des conteneurs ; l'installation classique
reste la référence.

## Adresse d'écoute

Par défaut, le service web écoute sur `127.0.0.1:8080`, derrière un reverse
proxy. L'IP et le port sont deux réglages séparés, sans crochets pour l'IPv6 :
options `-ip` et `-port`, puis variables `SMOKESTACK_LISTEN_IP` et
`SMOKESTACK_LISTEN_PORT` (placées par l'installeur dans
`/etc/smokestack/smokestack.env`), puis `config.json` (`listen_ip`,
`listen_port`, ou l'ancien `listen`). Après modification du fichier :
`systemctl restart smokestack`. Une valeur invalide arrête le service avec un
message qui nomme le réglage fautif.

## Ligne de commande

```
smokestack [-config F] [-ip IP] [-port P]    lance le service web
smokestack probe [-config FICHIER]           lance la sonde isolée
smokestack version | selftest
smokestack user add -email E [-role master]  crée un compte (mot de passe généré)
smokestack apikey list | create | revoke     clés d'API (create -email E -name N [-role R] [-days D])
smokestack languages [-default CODE]         liste les langues, choisit la langue par défaut
smokestack update [-force] PAQUET.zip        installe une version
smokestack rollback                          revient à la version précédente
smokestack release keygen | pack | latest    outils de publication
```

Après `install.sh`, la commande `smokestack` s'exécute toujours sous
l'utilisateur du service, même lancée avec `sudo`.

## Mises à jour

Une version est un ZIP contenant le binaire, un `manifest.json` (version,
plateforme, SHA-256) et la signature Ed25519 du manifeste. Qu'elle soit
installée depuis le back-office (*Instance → Updates*), en ligne de
commande ou automatiquement :

1. signature, plateforme et empreinte sont vérifiées ; un paquet non signé
   ou signé par une clé inconnue est refusé ;
2. le nouveau binaire passe son autotest ;
3. `config.db` est sauvegardée ;
4. le lien `current` bascule de façon atomique et le processus se relance en
   place (même PID) ;
5. si la nouvelle version échoue trois fois à démarrer, la précédente est
   restaurée automatiquement, et l'incident est inscrit dans l'historique.

Les mises à jour automatiques exigent toujours une signature de confiance.
Le service vérifie `latest.json` 2 minutes après chaque démarrage, puis à l'intervalle configuré
(un jour par défaut, de 1 heure à 30 jours, relu après chaque vérification). La vérification est active par défaut et se contente de
signaler ; l'installation automatique est un réglage distinct, désactivé par
défaut. Les versions de test (numéro avec un tiret, `0.2.0-rc1`) sont publiées
comme pre-releases GitHub et ne sont jamais proposées automatiquement.

## Dépôt et intégration continue

| Fichier | Rôle |
|---|---|
| `Makefile` | `build`, `test`, `dist` (paquets signés amd64/arm64), `release-key` |
| `.github/workflows/ci.yml` | vet, tests, autotest du binaire, syntaxe JS, installeur |
| `.github/workflows/release.yml` | sur tag `v*` : construit, signe, publie la release GitHub |
| `.github/dependabot.yml` | mises à jour hebdomadaires des dépendances et des actions |
| `release.pub` | clés publiques de confiance, compilées dans le binaire |

Publier une version : `git tag v0.2.2 && git push origin v0.2.2`. Les
instances en mise à jour automatique l'installent dans les heures qui suivent.

Les adresses du site officiel et du dépôt sont compilées dans le binaire
(`make dist OFFICIAL_URL=... REPO_URL=...`) ; la publication refuse de se
faire tant qu'elles contiennent `CHANGE-ME` (aujourd'hui : dépôt `github.com/nkglfr/smokestack`, qui sert aussi de site officiel).

## Isolation de la sonde

Par défaut, la sonde tourne dans **son propre processus** (`smokestack
probe`, service `smokestack-probe`), seul autorisé à ouvrir un socket brut
et prioritaire sur le CPU. Le service web, exposé à Internet, n'a plus ce
droit. Les deux dialoguent par un socket Unix.

- Horodatage des réponses ICMP et DNS par le noyau (`SO_TIMESTAMPNS`), poignée
  de main TCP lue dans `TCP_INFO` : la charge du processus ne s'ajoute jamais
  au temps de réponse mesuré.
- La sonde ne touche pas la base : cibles en mémoire, mesures dans une file
  non bloquante, un écrivain unique par lots sur une connexion dédiée.
- Accueil précalculé en tâche de fond, arbre et séries en cache, gzip,
  limite de 20 req/s par IP, lectures lourdes mises en file.

Banc sur 1 cœur saturé par 8 clients web, cibles en boucle locale (vraie
latence ≈ 0,03 ms) :

| Sous charge web | Avant | Sonde isolée |
|---|---|---|
| Médiane mesurée | 1,708 ms | **0,016 ms** |
| Pic mesuré | 50,5 ms | **0,041 ms** |
| API, p95 | 9–12 ms | 9–14 ms |

Détails et mode intégré (`--embedded`) : [DEPLOY.md, section 10](../DEPLOY.md#10-probe-isolation-and-performance).

## Ce qui tourne

| Boucle | Période | Rôle |
|---|---|---|
| ordonnanceur | 1 s | déclenche les passes dont l'offset correspond |
| rollups | 30 s | cascade samples → 1 min → 5 min → 1 h → 1 j |
| archive | 30 s | scellement horaire, upload S3, rotation par quota |
| purge | 6 h | applique la rétention par palier |

Les offsets de départ sont dérivés d'un hash de l'identifiant de cible :
les passes s'étalent sur l'intervalle au lieu de partir toutes à la
seconde ronde.

## Percentiles fusionnables

Chaque passe produit un DDSketch (histogramme à buckets logarithmiques,
γ = 1,02, erreur relative garantie à 1 %) sérialisé en 60 à 150 octets.
La fusion est une addition bucket à bucket, donc associative et exacte :
le p95 horaire calculé depuis 60 sketches d'une minute vaut le p95 des
échantillons bruts. Une moyenne de p95, elle, ne veut rien dire — c'est
l'erreur classique des outils de supervision.

`go test ./...` vérifie cette propriété sur 1 200 échantillons.

## Résolution automatique

L'API choisit la table selon la fenêtre demandée, le client ne connaît
que `from` et `to` :

| Fenêtre | Table | Pas |
|---|---|---|
| ≤ 6 h | `samples` | la passe elle-même |
| ≤ 4 j | `roll_1m` | 1 min |
| ≤ 45 j | `roll_5m` | 5 min |
| ≤ 500 j | `roll_1h` | 1 h |
| au-delà | `roll_1d` | 1 j |

Le zoom à la souris rappelle simplement `/api/v1/series` avec la nouvelle
plage ; la granularité suit toute seule.

## Stockage

Trois modes, dans `settings.storage`, modifiables à chaud par l'API.

- `s3` — les chunks horaires partent sur S3 et sont purgés localement.
- `local` — tout reste sur disque, borné par `quota_bytes` et par les
  seuils haut/bas.
- `hybrid` — local pendant `keep_local_hours`, puis S3, avec rotation.

La rotation évince d'abord les chunks déjà présents sur S3 (récupérables),
puis les plus anciens, jusqu'à repasser sous le seuil bas. Les agrégats
horaires et journaliers ne sont jamais évincés : ils pèsent quelques
centaines de mégaoctets pour dix ans.

L'upload S3 est signé en SigV4 à la main (≈ 70 lignes) plutôt que via un
SDK, ce qui garde l'arbre de dépendances à un seul module. Compatible
Scaleway, OVH, Backblaze, Cloudflare R2, MinIO et Ceph (`path_style`).

## API

Public :

```
GET  /api/v1/tree
GET  /api/v1/series?target=42&from=-3h
GET  /api/v1/charts?from=now-24h
GET  /api/v1/events?from=now-7d
GET  /api/v1/live                      (SSE)
GET  /healthz
GET  /badge/<slug>.svg                 badge d'état, image SVG (ci-dessous)
```

`from` et `to` acceptent un epoch, une date RFC3339 ou une expression
relative (`now-3h` ou sa forme courte `-3h`).

**Un badge est le même pour tout le monde.** `GET /badge/<slug>.svg` est une
image à deux cases pour le site de l'exploitant, un README ou une note
PeeringDB : le titre de la cible, puis son état tel que les pages publiques le
classent, dans les mêmes couleurs. `?metric=uptime&window=30d` (`24h`, `7d`,
`30d`, `1y`) affiche la disponibilité, `?metric=latency` la médiane courante,
et `?label=` remplace le titre, coupé à 40 caractères. Rien de l'appelant ne
change la réponse : une cible privée répond 404 exactement comme un slug qui
n'existe pas, une session n'en montre pas davantage, et **un jeton de partage
n'ouvre pas de badge** — un jeton dans un `<img src>` est un identifiant
publié à chaque lecteur de la page qui l'embarque. C'est ce qui permet aux
proxys d'images, celui de GitHub compris, de le garder une minute. La route
n'est pas limitée en débit, elle lit donc ce qui est déjà calculé : l'état et
la médiane dans la vue d'ensemble construite en tâche de fond — un badge ne la
construit jamais, et répond 503 jusqu'à la première construction — et la
disponibilité dans le cache d'une minute de la page cible, qu'une seule
requête remplit par cible pendant que les autres l'attendent : une page
chargée coûte au plus un calcul de disponibilité par minute. Le chiffre est
écrit comme la page cible l'écrit, une décimale (deux sous 1 %) avec le
séparateur décimal de la langue, de sorte que le badge et la page vers
laquelle il pointe ne se contredisent jamais ; une fenêtre que la cible n'a
pas couverte en entier affiche *depuis le <date>* au lieu de son nom, pour
qu'une cible créée la semaine dernière n'affiche pas un chiffre annuel. Quand
la disponibilité n'est pas publiée, le badge de disponibilité le dit en gris
plutôt que de répondre 404 : une image cassée sur une page que l'exploitant ne
maîtrise pas se lit comme une instance en panne. Les mots sont dans la langue
par défaut de l'instance. Le back-office donne le Markdown et le HTML à
coller, sous *Badge* à côté de chaque cible que la vue d'ensemble publique
affiche, construits sur l'adresse publique de l'instance (*Address of this
instance*).
Public, en Atom 1.0 (RFC 4287) :

```
GET  /feed.atom                        actualité de l'état de l'instance
GET  /t/<slug>/feed.atom               la même pour une cible publique
```

**Le flux est une seconde porte, pas une porte plus large.** Il est construit
à partir de l'aperçu public : une cible privée n'a pas de flux et n'apparaît
dans aucun, et un hôte s'y lit exactement comme sur la page de la cible —
masqué, ou absent pour une cible dont l'adresse reste privée. Une maintenance
y paraît dès que le bandeau l'aurait annoncée (sept jours avant) et jamais
quand elle a été saisie après coup ; les événements sont ceux que sert
`/api/v1/events`, changements de route exceptés ; aucun traceroute, aucune
sonde, aucun détail d'alerte n'y est jamais écrit. Les incidents détectés par
l'instance n'y sont ajoutés que si la page éditeur le demande
(`public_incidents`, désactivé par défaut), rédigés comme des enregistrements
et non comme des mesures. Un incident plus court que le délai d'alerte, ouvert
pendant une fenêtre de maintenance qui coupe l'alerte ou la mesure, sur une
cible dont les alertes sont coupées, ou décidé par une sonde désactivée
depuis, reste dehors. Les entrées couvrent les 30 derniers jours, 50 au plus,
dans la langue par défaut de l'instance, avec des identifiants `tag:`
construits à partir de l'hôte de l'instance, d'une date enregistrée à la
construction du premier flux (`feed_tag_date`) et de l'identifiant de la
ligne : un incident qui se termine met à jour son entrée au lieu d'en
ajouter une seconde, et aucune entrée ne dit quand sa ligne a été écrite. Un
flux est reconstruit au plus toutes les 30 secondes et porte un ETag.

Administration, avec `Authorization: Bearer <admin_token>` :

```
GET    /api/v1/admin/storage
PUT    /api/v1/admin/storage
GET    /api/v1/admin/targets
POST   /api/v1/admin/targets
DELETE /api/v1/admin/targets/{id}
POST   /api/v1/admin/categories
POST   /api/v1/admin/events
GET    /metrics                (rôle lecteur suffisant)
```

Une clé d'API (`Authorization: Bearer ssk_…`) s'emploie de la même façon,
avec le rôle qu'elle porte. Elle appartient à un compte, se crée dans
*Accounts → API keys* ou par `smokestack apikey create` sur l'hôte, et se
gère par :

```
GET    /api/v1/admin/apikeys        ses clés ; un admin voit celles de tous les comptes
POST   /api/v1/admin/apikeys        {"name":"ansible","role":"admin","days":90}
DELETE /api/v1/admin/apikeys/{id}   révocation, immédiate
```

Les routes des cibles et des catégories exigent pour l'instant le rôle admin,
d'où la clé admin donnée à Ansible ci-dessus.

Ingestion depuis une sonde distante (`Authorization: Bearer <jeton de sonde>`) :

```
POST /api/v1/ingest
{"probe":"par-01","seq":42,"batch":[
  {"target_id":7,"ts":1757768460,"sent":20,"lost":0,"rtt_us":[8412,8390]}
]}
```

Exemples :

```bash
TOKEN=$(sudo jq -r .admin_token /etc/smokestack/config.json)

curl -s localhost:8080/api/v1/tree | jq

curl -s -X POST localhost:8080/api/v1/admin/categories \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"slug":"transit","menu_fr":"Transitaires","menu_en":"Transit"}'

curl -s -X POST localhost:8080/api/v1/admin/targets \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"category_id":2,"title":"Transitaire exemple","host":"192.0.2.1",
       "interval_s":30,"packets":10,"spacing_ms":200,"timeout_ms":1500}'

curl -s -X POST localhost:8080/api/v1/admin/targets \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"category_id":2,"title":"Résolveur exemple","host":"192.0.2.53","family":4,
       "proto":"dns","dns_name":".","dns_type":"NS"}'

curl -s -X PUT localhost:8080/api/v1/admin/storage \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"mode":"hybrid",
       "s3":{"endpoint":"s3.fr-par.scw.cloud","bucket":"smoke-prod",
             "prefix":"par-01","region":"fr-par",
             "access_key":"SCW...","secret_key":"...","path_style":false},
       "local":{"quota_bytes":21474836480,"high_watermark":0.85,
                "low_watermark":0.70,"keep_local_hours":48}}'

curl -s localhost:8080/api/v1/admin/storage -H "Authorization: Bearer $TOKEN" | jq .report
```

Le secret S3 ne ressort jamais de l'API ; un `PUT` sans `secret_key`
conserve celui déjà en base.

### Métriques Prometheus

`GET /metrics` sert le format texte d'exposition 0.0.4 à tout appelant
authentifié, à partir du rôle lecteur, cibles privées comprises. Il est
écrit à la main : la bibliothèque cliente serait un second module. Une
collecte lit la table `live`, les statuts que l'alerteur a calculés à son
dernier tour, les petites tables de `config.db` et les compteurs de la
chaîne d'écriture — jamais les échantillons ni les agrégats. Mille cibles
vues de trois sondes se collectent en 7 ms environ sur un portable :
30 000 séries, 3,5 Mio, 150 Kio compressés. Le point d'accès partage la
limite de débit de l'API, 20 requêtes/s par IP cliente, qu'aucun intervalle
de collecte n'approche.

Aucun hôte, port ni adresse n'est exporté, quoi que l'appelant puisse lire
ailleurs : ce que Prometheus conserve échappe aux règles de visibilité de
l'instance. Les instants sont des horodatages Unix plutôt que des durées,
comme Prometheus le recommande : la vie restante d'un certificat est sa date
d'expiration, et le silence d'une sonde vaut `time()` moins son dernier
rapport.

Ci-dessous, *cible* désigne les étiquettes `target` (slug), `target_id`,
`category` et `proto`.

| Famille | Étiquettes | Contenu |
|---|---|---|
| `smokestack_target_rtt_median_seconds`, `smokestack_target_rtt_p95_seconds` | cible, `probe` | Dernière passe ; absente quand rien n'est revenu ou que la passe est périmée |
| `smokestack_target_loss_ratio` | cible, `probe` | Dernière passe, de 0 à 1 ; absente quand la passe est périmée |
| `smokestack_target_last_pass_timestamp_seconds` | cible, `probe` | |
| `smokestack_target_status` | cible, `probe`, `state` | Ensemble d'états : `ok`, `warn`, `crit`, `nodata`, `maint` ; rafraîchi par l'alerteur chaque minute |
| `smokestack_target_info` | cible, `title`, `public` | Toujours 1 |
| `smokestack_target_in_maintenance`, `smokestack_target_incident_open` | cible | 0 ou 1 |
| `smokestack_target_certificate_valid`, `smokestack_target_certificate_expiry_timestamp_seconds` | cible | Cibles TCP dont le certificat a été inspecté |
| `smokestack_probe_enabled` | `probe` | |
| `smokestack_probe_last_report_timestamp_seconds` | `probe` | Sondes actives qui ont déjà rendu compte |
| `smokestack_write_queue_length`, `smokestack_write_queue_capacity`, `smokestack_write_last_batch_duration_seconds` | | La chaîne d'écriture |
| `smokestack_measurements_written_total`, `smokestack_measurements_dropped_total`, `smokestack_measurements_write_failed_total` | | Compteurs depuis le démarrage du service : mesures enregistrées dans `metrics.db`, refusées par une file d'écriture pleine, et prises dans un lot dont l'écriture a échoué |
| `smokestack_archive_chunks_pending_upload`, `smokestack_archive_local_bytes` | | L'archive brute |
| `smokestack_database_size_bytes` | `database`, `file` | `config` ou `metrics`, `main` ou `wal` |
| `smokestack_build_info` | `version`, `goversion` | Toujours 1 |

Un couple cible et sonde n'est exporté que tant que la sonde est active et
mesure encore la cible : la table `live` garde une ligne après l'arrêt de
l'une ou de l'autre, et l'exporter présenterait un chiffre figé comme
actuel. Pour la même raison, une passe est périmée dès qu'elle est plus
ancienne à la fois que trois intervalles de la cible et que les cinq minutes
au-delà desquelles l'alerteur déclare une sonde silencieuse : son temps de réponse
et sa perte sont omis, pour qu'une sonde tombée pendant une panne ne
rapporte pas sa dernière perte indéfiniment. L'horodatage de sa dernière
passe reste, et le silence s'y lit.

## Garde-fous

La création de cible refuse une rafale qui ne tient pas dans 75 % de
`interval_s`, et le coût d'une rafale dépend du protocole. ICMP et DNS
émettent pendant que les paquets précédents sont encore en vol : leur rafale
vaut `packets × spacing_ms + timeout_ms` et, à 30 secondes, cela impose 10
paquets espacés de 200 ms plutôt que les 20 paquets par seconde de SmokePing.
TCP, l'écho UDP, NTP, HTTP et SSH attendent chaque réponse : un délai
d'attente peut être consommé à chaque requête, et leur rafale vaut
`(packets − 1) × max(spacing_ms, timeout_ms) + timeout_ms` — les mêmes 10
paquets espacés de 200 ms, avec un délai de 3 s, prennent 30 s et non 5 s, et
ne tiennent pas dans un intervalle de 30 s. Le contrôle s'applique à
l'écriture : une cible enregistrée avant cette distinction continue de
fonctionner et c'est le panneau de conseils qui la signale.

## Cibles DNS

Un résolveur peut continuer de répondre à l'ICMP depuis son noyau pendant que
chaque requête attend l'expiration du client, si bien qu'un ping ne dit rien de
sa capacité à résoudre ; sur une instance de production, un résolveur en panne
pendant plus d'une heure ne s'est vu que sous forme de pertes sur les cibles
qui dépendaient de lui. Une cible `dns` envoie une
requête par paquet, en UDP, récursion demandée, pour le `dns_name` et le
`dns_type` qu'elle indique — `. NS` par défaut, la requête d'amorçage à
laquelle tout résolveur récursif répond depuis son cache : le chiffre est celui
du résolveur, et le nom d'aucun tiers n'est interrogé. Le type est l'un de
`A`, `AAAA`, `NS`, `SOA`, `MX`, `TXT` ; le port vaut 53 par défaut. NOERROR et
NXDOMAIN sont des réponses, tronquées comprises, puisque c'est le résolveur
qu'on chronomètre. SERVFAIL est une perte. REFUSED est une perte signalée
comme une configuration à corriger, comme l'écho UDP signale un port où rien
n'écoute.

Les requêtes d'une rafale partent à l'espacement de la cible sans s'attendre
les unes les autres, comme les échos ICMP : un résolveur muet retient une
passe le temps de la rafale plus le délai d'attente, dans les
`packets × spacing_ms + timeout_ms` que l'intervalle contrôle. Une réponse ne
compte que si elle arrive sur le socket connecté à l'adresse et au port
interrogés, dans le délai d'attente de sa propre requête, et reprend
l'identifiant aléatoire et la question de cette requête : une réponse n'est
jamais chronométrée contre une autre requête, et celle qui arrive après son
délai est perdue, quelle que soit la place de sa requête dans la rafale. La
seule réponse admise sans la question est un en-tête d'erreur nu portant le
bon identifiant, la façon dont Unbound refuse un client que son contrôle
d'accès écarte : il compte comme la perte qu'il nomme, jamais comme une
réponse. Seuls l'en-tête et la question sont lus, à des positions fixes : rien
dans une réponse n'est suivi. La requête ne porte pas d'enregistrement EDNS,
la réponse tient donc en 512 octets. La requête est effacée sur tout autre
protocole plutôt que refusée, pour qu'un simple changement de protocole ne
soit jamais refusé à cause d'un champ que l'appelant n'a pas envoyé, et une
cible qui cache son adresse cache aussi son nom interrogé dans l'arbre public.
Une demande de double vérification n'a pas de place pour une requête : les
cibles DNS y sont refusées, et la décomposition reste propre au TCP.

## Limites actuelles

- IPv6 vérifié par tests unitaires seulement (paquets construits) ; à valider sur un hôte double pile.
- Archive en NDJSON gzip, pas encore en Parquet.
- Le catalogue de cibles prêtes à activer reste volontairement court.
- Gestion des sondes distantes à venir.

## Page éditeur

`GET /api/v1/site` expose les métadonnées de l'instance, rendues par
`/about` dans les dix langues. Le téléphone du NOC n'apparaît jamais sur la page
publique : il n'est renvoyé qu'aux appels authentifiés.

```bash
curl -s -X PUT localhost:8080/api/v1/admin/site \
  -H "Authorization: Bearer $TOKEN" -d '{
    "title":"Latence — Exemple Télécom",
    "org":"Exemple Télécom SAS",
    "asn":"AS64500",
    "owner":"NOC Exemple Télécom",
    "email":"contact@example.net",
    "noc_email":"noc@example.net",
    "noc_phone":"+33 1 00 00 00 00",
    "url":"https://www.example.net",
    "peeringdb":"https://www.peeringdb.com/asn/64500",
    "location":"Paris, FR",
    "timezone":"Europe/Paris",
    "description":"Mesures depuis notre réseau vers des destinations publiques.",
    "legal":"Éditeur : Exemple Télécom SAS — hébergement propre."
  }'
```

## Fédération

Composant `federation`, désactivé par défaut. Chaque instance possède une
paire de clés Ed25519 (`/var/lib/smokestack/fed.key`, 0600) et une empreinte
courte que deux opérateurs comparent hors bande avant d'approuver.

Les requêtes inter-instances sont signées **au niveau du message**, pas du
transport : en-têtes `X-Fed-ASN`, `X-Fed-Timestamp`, `X-Fed-Nonce`,
`X-Fed-Signature`, sur `MÉTHODE \n CHEMIN \n TS \n NONCE \n sha256(corps)`.
Tolérance d'horloge de 5 minutes, cache de nonces contre le rejeu. Ça passe
derrière n'importe quel reverse proxy sans plomberie de certificats.

```json
"federation": {
  "enabled": true,
  "asn": "AS64500",
  "org": "Exemple Télécom SAS",
  "base_url": "https://latence.example.net",
  "anchors": ["192.0.2.1", "2001:db8::1"]
}
```

Appairage :

```bash
curl -s localhost:8080/api/v1/admin/fed/identity \
  -H "Authorization: Bearer $TOKEN" | jq -r .fingerprint

curl -s -X POST localhost:8080/api/v1/admin/fed/peers \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"url":"https://latence.autre-operateur.net"}'
# → compare l'empreinte retournée avec celle communiquée par l'opérateur

curl -s -X POST localhost:8080/api/v1/admin/fed/peers/2/trust \
  -H "Authorization: Bearer $TOKEN"
```

Approuver un pair crée automatiquement les cibles de mesure vers ses ancres,
dans une catégorie « Fédération ». Toutes les cinq minutes, chaque instance
pousse aux autres ses mesures vers leurs ancres : la matrice inter-AS se
construit d'elle-même (`GET /api/v1/fed/matrix`).

### Alerting NOC

Quand une ancre fédérée dépasse 5 % de perte sur dix minutes, un incident
est ouvert et diffusé aux pairs pour corroboration. La notification sortante
n'est envoyée que si **quatre conditions** sont réunies :

1. au moins 3 observateurs indépendants ont corroboré ;
2. le préavis de 5 minutes est écoulé ;
3. l'AS mis en cause n'a pas acquitté via `/api/v1/fed/ack` ;
4. l'AS mis en cause est un pair approuvé, qui a donc consenti en
   rejoignant — aucun mail non sollicité vers un AS non membre.

Fenêtre de suppression de 6 heures par couple (AS, cible). Le message est
un constat corroboré, pas un diagnostic, et le dit explicitement.

```bash
curl -s -X PUT localhost:8080/api/v1/admin/fed/notify \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"enabled":true,"smtp_host":"smtp.example.net","smtp_port":587,
       "smtp_user":"noc@example.net","smtp_pass":"...",
       "from":"noc@example.net","webhook_url":"https://mattermost/hooks/xxx"}'
```

### Ce qui n'est pas implémenté

La mesure à la demande vers un préfixe tiers est volontairement absente :
c'est le vecteur d'amplification et de reconnaissance. Si elle arrive, elle
sera restreinte aux préfixes dont le demandeur prouve l'origine par ROA.
La localisation du saut fautif par intersection de traceroutes n'est pas
là non plus — il faut d'abord que la matrice tourne en production.

## Back-office web

`https://votre-instance/admin`

Au premier accès, aucun compte n'existe : l'écran d'amorçage crée le compte
**master**, à condition de saisir le code d'installation affiché dans le journal
du service (et écrit dans `setup-code`). La fenêtre se referme dès qu'un compte
existe — l'endpoint `/api/v1/auth/setup` renvoie 409 ensuite.

### Rôles

| Rôle | Périmètre |
|---|---|
| `master` | tout, y compris la gestion des comptes |
| `admin` | configuration, fédération, stockage, page éditeur — pas les comptes |
| `editor` | cibles et catégories seulement |
| `viewer` | lecture seule |

Il doit toujours rester au moins un master actif : le dernier ne peut être ni
supprimé, ni rétrogradé, ni désactivé.

### Sécurité de la session

- Mots de passe en PBKDF2-HMAC-SHA256, 210 000 itérations, sel de 16 octets,
  implémenté en stdlib pour ne pas ajouter de dépendance.
- Cookie de session `HttpOnly`, `SameSite=Lax`, `Secure` dès que la requête
  arrive en HTTPS (directement ou via `X-Forwarded-Proto`). Jeton de 32 octets
  stocké haché en base, durée de 12 heures.
- Jeton CSRF exigé sur toute méthode mutante en mode cookie.
- 8 tentatives de connexion par IP et par tranche de 10 minutes, message
  d'erreur identique que le compte existe ou non. La vérification du mot de
  passe actuel, lors d'un changement de mot de passe, compte comme une
  tentative.
- Un changement de mot de passe ou une désactivation ferme toutes les sessions
  du compte.
- Le jeton `admin_token` de `config.json` continue de fonctionner en `Bearer`
  pour l'automatisation, et vaut `master`. Le CSRF ne s'applique pas à ce mode.
- Une clé d'API est l'alternative qui ne donne pas tout : elle agit au nom de
  son compte avec le plus bas de deux rôles, celui qu'elle a reçu — jamais
  au-dessus de celui du créateur, jamais `master` — et celui qu'a le compte au
  moment de l'appel. Rétrograder le compte rétrograde ses clés ; le désactiver
  ou le supprimer les supprime, pour qu'un compte compromis puis réactivé ne
  rende pas ses clés à l'intrus. Un changement de mot de passe les laisse en
  place. Une clé ne crée ni compte ni clé, ne change pas le mot de passe de
  son compte, n'exige pas de CSRF, et lit les cibles privées sur les routes
  publiques comme une session. Ce qu'elle peut créer par ailleurs — liens de
  partage, jetons de sonde, pairs de fédération — survit à sa révocation :
  c'est là qu'il faut regarder après une fuite. Affichée une seule fois,
  stockée hachée en SHA-256 (un hachage lent protège un mot de passe devinable,
  pas 256 bits aléatoires) ; le préfixe `ssk_` sert aux détecteurs de secrets.
  Dernière utilisation enregistrée au plus une fois par minute.
- Journal d'audit : connexions, échecs, créations, décisions d'appairage, et,
  sur chaque entrée écrite pour une requête faite avec une clé d'API, la clé.
  Les modifications des cibles, catégories, événements, réglages du site,
  stockage et pairs de fédération, entre autres, n'y sont pas encore écrites.

## Appairage en deux temps

Chaque instance expose une page publique `/pairing` qui affiche son AS, son
organisation, son empreinte de clé et ses ancres. C'est l'URL à communiquer.

```
A                                    B
│  ajoute https://B/pairing
│  GET  B/api/v1/fed/profile         → lit la clé et l'empreinte de B
│  POST B/api/v1/fed/pairing/request → demande signée avec la clé de A
│                                      B enregistre "in / pending"
│                                      202, rien n'est approuvé
│                                    ┌ l'admin de B voit la demande
│                                    │ compare l'empreinte hors bande
│                                    └ accepte → B approuve A
│  POST A/api/v1/fed/pairing/response ← réponse signée avec la clé de B
│  A vérifie la signature contre la clé lue à l'étape 1
│  A approuve B                        appairage établi des deux côtés
```

Ce que ça garantit : la signature de la demande prouve la possession de la clé
annoncée, pas l'identité. C'est la comparaison d'empreinte par un humain qui
fait la confiance, et l'accord est requis **des deux côtés** — A a choisi
d'envoyer, B a choisi d'accepter. La réponse doit être signée par la clé que A
a lue dans le profil public au départ, ce qui empêche un tiers de répondre à sa
place. Le jeton d'appairage corrèle demande et réponse et interdit le rejeu.

Accepter une demande approuve le pair et crée automatiquement les cibles de
mesure vers ses ancres, dans une catégorie « Fédération ».

### En ligne de commande

```bash
# notre empreinte, à communiquer à l'autre opérateur
curl -s localhost:8080/api/v1/admin/fed/identity \
  -H "Authorization: Bearer $TOKEN" | jq -r .fingerprint

# demander un appairage
curl -s -X POST localhost:8080/api/v1/admin/fed/pairing \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"url":"https://smokestack.autre.fr/pairing","justification":"Nous peerons sur les mêmes IX et partageons des clients.","public_listing":true}'

# lister les demandes, puis décider
curl -s localhost:8080/api/v1/admin/fed/pairing -H "Authorization: Bearer $TOKEN" | jq
curl -s -X POST localhost:8080/api/v1/admin/fed/pairing/3/decide \
  -H "Authorization: Bearer $TOKEN" -d '{"accept":true}'
```

### À faire avant d'exposer sur Internet

Mettre un reverse proxy en TLS devant — le cookie ne passe en `Secure` qu'en
HTTPS. Uniquement `proxy_pass`, jamais de `root` ni d'`alias` : le binaire ne
sert aucun fichier depuis le disque, et c'est ce qui garantit que `config.db`,
`metrics.db` et `fed.key` restent inatteignables par une URL.

## Langues

Chaque langue est un fichier JSON dans `web/i18n/` (embarqué dans le binaire).
**L'anglais (`en.json`) est la référence obligatoire** : sans lui, smokestack
refuse de démarrer. Toute clé absente d'une autre langue s'affiche en anglais.

Livrées, toutes complètes : `en` (référence), `da` (danois), `de` (allemand), `es` (espagnol), `fr`, `it` (italien), `nb` (norvégien bokmål), `nl` (néerlandais), `pt` (portugais), `sv` (suédois). `smokestack languages` les liste et `-default CODE` choisit la langue par défaut de l'instance.

Ajouter ou corriger une langue sans recompiler :

```sh
cp web/i18n/en.json /var/lib/smokestack/i18n/it.json   # puis traduire
# back-office → Languages → Reload
```

Les fichiers acceptent des objets imbriqués (`{"home":{"faults":"…"}}` → `home.faults`)
et des variables (`{n}`, `{total}`). Les métadonnées vivent sous `_meta` : `name`
(nom natif), `dir` (`ltr` ou `rtl`) et `flag`, le code pays à deux lettres dont
l'en-tête tire le drapeau — la paire d'indicateurs régionaux — si bien que le
menu des langues n'a ni image à servir ni liste à tenir à jour. Au chargement,
chaque langue est comparée à
l'anglais : clés manquantes, clés inconnues et **variables divergentes** sont
signalées dans le back-office. Le test `TestI18nFiles` échoue si une langue
livrée est incomplète.

Côté navigateur, `i18n.js` choisit la langue ainsi : `?lang=`, choix mémorisé,
langues du navigateur, langue par défaut de l'instance (page éditeur), anglais.

## Appairage — justification, note privée, affichage public

Une demande d'appairage porte :

| Champ | Obligatoire | Vu par |
|---|---|---|
| Justification (≥ 20 caractères) | oui | l'administrateur distant |
| Note privée | non | l'administrateur distant |
| Contact signataire | non | l'administrateur distant |
| Accord d'affichage public | — | les deux côtés |

La réponse (acceptation ou refus) peut porter une **réponse privée**, visible
seulement par le demandeur. Aucun de ces textes n'apparaît sur une page publique.

**Affichage public : double consentement.** Un appairage n'est listé sur
`/federation` que si les deux administrateurs l'ont accepté. Chacun peut le
masquer à tout moment ; aucun ne peut l'afficher sans l'accord de l'autre
(`PATCH /api/v1/admin/fed/peers/{id}` refuse `public:true` sans consentement).

## Réseau hôte (RIPEstat + PeeringDB)

La page `/network` décrit l'AS qui héberge l'instance :

- **RIPEstat** (routage observé) : titulaire, pays, préfixes v4/v6 annoncés,
  nombre de voisins amont/aval, principaux voisins amont ;
- **PeeringDB** (déclaratif) : type, politique de peering, trafic, ratio,
  as-set IRR, présence aux points d'échange, datacenters.

Cache de 24 h en base, actualisation en tâche de fond. Le service ne répond que
pour **notre AS et nos pairs approuvés** : l'instance n'est pas un proxy ouvert.
Une clé PeeringDB facultative (`"peeringdb_api_key"` dans `config.json`)
relève les limites de requêtes anonymes.

```sh
curl https://smokestack.exemple.fr/api/v1/asn          # notre AS
curl https://smokestack.exemple.fr/api/v1/asn/64501    # un pair approuvé
```

## Pages publiques

| Page | Contenu |
|---|---|
| `/` | état général, défauts, cibles critiques, catégories, détail avec zoom |
| `/federation` | pairs publics, latence dans les deux sens, matrice inter-AS |
| `/network` | réseau hôte, RIPEstat + PeeringDB |
| `/pairing` | identité, empreinte, marche à suivre |
| `/about` | exploitant, contacts, méthode |

Toutes partagent `app.css` (thème sombre automatique), `i18n.js` et `app.js`.

Chaque page publique annonce aussi le flux Atom de l'instance dans son en-tête,
et une page de cible le sien à côté, pour un lecteur qui trouve les flux à
partir de l'adresse d'une page ; le pied de page renvoie au flux de l'instance
(voir la section API).
**Masquer une page relève de la présentation, pas de la politique.** La
navigation omet déjà une page que la configuration rend vide — Fédération et
Appairage sans fédération, Réseau hôte sans numéro d'AS — et l'exploitant peut
en plus masquer n'importe laquelle de ces trois (`hidden_pages` dans
`PUT /api/v1/admin/site`). Une page masquée disparaît du menu, des liens des
autres pages et du sitemap, et son adresse, fichier `.html` compris, répond 404
plutôt que de rediriger, pour qu'un moteur de recherche l'oublie. Les API
derrière elle continuent de répondre : les pairs appellent `/api/v1/fed/*` quoi
que publie cette instance, et l'appairage ne passe jamais par la page HTML, si
bien que masquer Appairage ne peut pas le casser en silence. La fédération se
coupe dans le fichier de configuration. Accueil et À propos ne se masquent pas :
À propos est l'endroit où l'exploitant est identifiable et joignable. Le
réglage nomme ce qui est masqué, donc une instance mise à jour depuis une
version antérieure ne masque rien.

## IPv6 et traceroute sur anomalie

Chaque cible porte une famille d'adresses (auto, IPv4, IPv6) ; la sonde ouvre
un socket ICMP et un socket ICMPv6. Après chaque passe, elle compare perte et
médiane à une référence glissante propre à la cible ; à la sortie de cette
référence, elle lance un traceroute ICMP sur des sockets dédiés (le TTL du
socket de mesure n'est jamais modifié). Garde-fous : 15 min entre deux traces
d'anomalie par cible, 30 par heure au total, une à la fois. Un chemin de
référence est enregistré chaque jour sur les cibles saines ; le back-office
surligne les routeurs de ce chemin qui ont changé ou ne répondent plus. Un
routeur qui renvoie « inaccessible » n'est jamais pris pour la destination : il
est noté `!N`, `!H` ou `!A` et le chemin s'arrête là. Traceroutes non publics
par défaut (les sauts révèlent l'intérieur du réseau).

Les sauts portent le DNS inverse et l'AS d'origine (Team Cymru). Un saut posé
sur un point d'échange est nommé depuis PeeringDB : un LAN de peering n'est
annoncé nulle part, le routage mondial n'en sait rien, et c'est justement le
saut où deux réseaux se rencontrent. Les préfixes des points d'échange sont
récupérés une fois par semaine et conservés dans `config.db` ; le membre qui
tient une adresse est demandé en arrière-plan. Les sauts sont renommés à la
lecture d'une trace, pour qu'une résolution ratée le jour de la mesure ne
laisse pas un trou définitif dans le chemin.

Le back-office et les messages du serveur sont en anglais ; les pages
publiques restent traduites (anglais de référence, français, allemand,
espagnol).
