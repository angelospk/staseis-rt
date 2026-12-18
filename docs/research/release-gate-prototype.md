# Offline release gate — Refs #185, #188

## Slice A (2026-12-17): διαχωρισμός publication από promotion

Το Slice A υλοποιεί το συμφωνημένο συμβόλαιο μετά την Astra 6.3 Medium review. Το branch
`t3/promote-slice-a` μένει προς review και δεν αλλάζει production μέχρι να γίνει merge και
να τρέξει εγκεκριμένο promotion.

- `.github/workflows/image.yml` τρέχει μόνο σε push tag `v*` και manual dispatch με ρητό
  πλήρες SHA. Χτίζει immutable version ή `sha-<short>` tag. Δεν τρέχει σε push `main` και
  δεν μπορεί να κινήσει `latest` (δεν υπάρχει metadata-action implicit semver latest).
- `.github/workflows/build-image.yml` είναι reusable `workflow_call` με υποχρεωτικό
  `sha` και tags. Κάνει checkout το ακριβές SHA, ελέγχει `git rev-parse HEAD`, χτίζει μία
  φορά `linux/amd64,linux/arm64` με `REVISION=<sha>`, γράφει label revision και επιστρέφει
  το manifest `digest`. Απορρίπτει `latest` tag.
- `.github/workflows/promote.yml` είναι ο μόνος παραγωγός του `latest`. Τρέχει με cron
  `7 0,1 * * *` UTC και manual `workflow_dispatch`. Ο `promote.py plan` ελέγχει παράθυρο
  `[03:00, 04:00)` `Europe/Athens`, τρέχον `main`, green `ci.yml` push/main για το ίδιο
  SHA και τα jobs `test` + `openapi` του ίδιου run/attempt, release ordering και ένα
  επιτυχημένο scheduled promotion ανά ημερομηνία Αθήνας. Το `build` job καλεί το reusable
  workflow μία φορά. Το `smoke` job ελέγχει manifest digest, πλατφόρμες amd64/arm64,
  revision label και τρέχει το ίδιο digest με `serve -h` χωρίς δίκτυο. Το `promote` job
  κάνει ξανά main/CI/window/ordering recheck, συγκρίνει το τρέχον `latest` digest, κινεί
  `latest` με `docker buildx imagetools create --tag ...:latest ...@<digest>` μόνο αν
  διαφέρει, και επαληθεύει ότι το νέο `latest` digest είναι ίσο με το δοκιμασμένο. Σε
  mismatch επιχειρεί επαναφορά του προηγούμενου `latest` και αποτυγχάνει.
- `concurrency: promote-production`, `cancel-in-progress: false`: scheduled και manual
  promotions σειριοποιούνται. Ένα stale run δεν μπορεί να περάσει το ordering recheck.
- Manual dispatch: υποχρεωτικό πλήρες 40-char SHA ίσο με το τρέχον `main` και μη κενό
  `reason`. Παρακάμπτει **μόνο** το χρονικό παράθυρο· CI, smoke, digest, ordering και
  rechecks παραμένουν υποχρεωτικά. Δεν επιτρέπεται hotfix/rollback σε παλιό ή unreviewed SHA.
- DST: το cron δίνει 03:07 το χειμώνα και το καλοκαίρι. Την άνοιξη (spring forward) δεν
  υπάρχει 03:xx τοπική ώρα στα δύο runs, οπότε και τα δύο κάνουν skip/report. Το φθινόπωρο
  (fall back) υπάρχει 03:07 δύο φορές με την ίδια ημερομηνία Αθήνας· το πρώτο επιτυχές
  scheduled promotion καταγράφεται και το δεύτερο κάνει skip. Ένα skip run έχει
  `conclusion=success` αλλά το promotion step είναι skipped, άρα δεν μετράει ως promotion.
- Permissions: `plan`/`promote` έχουν `contents: read`, `actions: read` (και `packages: write`
  στο `promote` job), `build` έχει `packages: write`, `smoke` έχει `packages: read`. Κανένα
  PR code δεν τρέχει με package write. Τα checkouts έχουν `persist-credentials: false`.
- Smoke όριο: το `serve -h` και ο manifest/revision έλεγχος δεν αποδεικνύουν service
  readiness ούτε πραγματικές upstream απαντήσεις. Production hosts συνεχίζουν να τραβούν
  `latest` κάθε 10 λεπτά. Host-side window enforcement (Slice C) και branch protection /
  native auto-merge (Slice B) δεν είναι ενεργά· χρειάζονται ξεχωριστή έγκριση. Το παρόν
  έγγραφο δεν υπόσχεται ακόμη μηδενικό κενό ή πλήρες nightly σύστημα του #189.
- Το `AGENTS.md` περιγράφει πλέον αυτό το συμβόλαιο. Το #243 («merge around 03:00»)
  συγχωνεύτηκε πριν από το Slice A, βασιζόταν στο παλιό μοντέλο «merge → rebuild/restart» και
  αντικαθίσταται από αυτό το κείμενο.

## Ιστορικό προ-Slice-A: Απόφαση rollout: NO-GO για παραγωγή

Τα παρακάτω αφορούν το αρχικό offline/shadow slice πριν το Slice A και διατηρούνται ως
ιστορικό. Το αρχικό offline slice αποδεικνύει την πολιτική με συνθετικά στοιχεία.
Η νεότερη ενότητα «Shadow CI slice» περιγράφει την εγκεκριμένη επέκταση. Δεν συνδέει GitHub, registry ή
hosts. Δεν αλλάζει workflows, δημοσίευση, timers, credentials ή branch protections.
Δεν εγκρίνει το γενικό σχέδιο του draft #189. Δεν εξαρτάται από το Data thread.

Το isolated worktree ξεκίνησε από `origin/main`:
`420d7069385bfa653bc9d6dc1c70fc3308c06398` (2026-12-16).
Δεν έγινε push, PR, merge, image publication ή SSH πρόσβαση.

## Τι παρατηρήθηκε στο δημοσιευμένο repo/CI

- Τα `.github/workflows/ci.yml` και `image.yml` ξεκινούν ανεξάρτητα από push στο main.
  Το image workflow δημοσιεύει `latest`, SHA και version tags χωρίς εξάρτηση από CI.
- Στο SHA `d2acb97974fbac9ca8090a5a0875ee5ff9a046ff`, το
  [build/push step](https://github.com/angelospk/staseis-rt/actions/runs/48757565675/job/149888822748)
  τελείωσε στις **2026-12-11 09:50:02 UTC**. Το image job τελείωσε 09:50:14.
  Το [race test](https://github.com/angelospk/staseis-rt/actions/runs/48757565686/job/149888822569)
  τελείωσε 09:50:34 και το CI job 09:50:38. Επιβεβαιώθηκαν μέσω read-only GitHub API
  για run/job metadata και step timestamps σε αυτή τη συνεδρία. Δεν διαβάστηκαν secrets.
  Άρα το image δημοσιεύθηκε πριν ολοκληρωθούν τα tests. **Δεν προκύπτει ότι ελαττωματική
  έκδοση έφτασε live.** Και τα δύο jobs τελικά πέτυχαν.
- Το merged #234 περιέχει stop/replace, bounded readiness, rollback, failure quarantine
  και recovery. Τα scripts κάνουν pull `latest`, έπειτα εκκινούν με immutable local image ID.
  Δεν ελέγχουν CI ή provenance του registry digest.
- Το τελευταίο δημοσιευμένο σχόλιο του #185 (2026-12-12 08:45 UTC) αναφέρει εγκατάσταση,
  up-to-date ticks και host-busy skip. Λέει ρητά ότι η αντικατάσταση είχε γίνει με τα παλιά
  scripts και ότι τα νέα δεν είχαν εκτελέσει replacement/rollback. Αυτό είναι αναφορά
  εγκατάστασης, **όχι δική μας παρατήρηση live replacement ή rollback**. Δεν συνδεθήκαμε
  σε host, δεν διαβάσαμε journals και δεν προκαλέσαμε deploy.
- Το draft #189 περιέχει ευρύτερο σχέδιο. Παραμένει εκτός έγκρισης για αυτή την εργασία,
  ανεξάρτητα από παλαιότερη διατύπωση έγκρισης μέσα στο ίδιο το draft.

## Αναπαραγωγή χωρίς δίκτυο ή Docker daemon

Προϋποθέσεις: Bash, Python 3, jq και τα συνήθη Linux εργαλεία (`setsid`, `flock`, `timeout`).
Από τη ρίζα του worktree:

```bash
bash deploy/oracle/deploy_test.sh
python3 scripts/release-gate/check.py scripts/release-gate/fixtures/ready.json --now 1800000000
```

Το δεύτερο command επιστρέφει exit 0 και μόνο το επιτρεπτό `ghcr.io/...@sha256:...`.
Το `--now` παγώνει το ρολόι για τα fixtures. Χωρίς αυτό, το παλιό fixture απορρίπτεται.
Αρνητική περίπτωση: `python3 scripts/release-gate/check.py /nonexistent` επιστρέφει 1,
`not-ready` στο stderr και **κενό stdout**. Το caller πρέπει να ελέγχει το exit status.

Το υπάρχον `deploy_test.sh` διατηρεί τα fake Docker/curl και εκτελεί τα πραγματικά
`atrt-thess-deploy` / `atrt-citybus-deploy` ως entry points. Όπως πριν, δουλεύει σε
προσωρινά αντίγραφα με δικό τους config, lock και state. Μόνο στα αντίγραφα προστίθεται
η δυνατότητα εισαγωγής του επιτρεπτού registry digest. Τα production scripts δεν αλλάζουν.
Το gate είναι συνδεδεμένο μόνο στο νέο τμήμα του harness.

Στην τελική εκτέλεση της συνεδρίας, το command επέστρεψε **exit 0, 111 PASS**:
25 προϋπάρχοντα scenarios, 2 fail-open baselines, 76 αρνήσεις gate και 8 gated
replacement/rollback scenarios. Πέρασαν επίσης `bash -n`, Python AST parsing και
`git diff --check`. Δεν άλλαξε Go κώδικας και δεν επαναλήφθηκε ολόκληρο το Go CI.
Το ShellCheck δεν ήταν εγκατεστημένο σε αυτό το περιβάλλον.

## Πολιτική του prototype

Τα JSON είναι **normalized, trusted test inputs**, όχι GitHub API responses ή αποδείξεις
αυθεντικότητας. Το gate απαιτεί:

1. Το candidate SHA να είναι το τρέχον main SHA του snapshot. Snapshot ηλικίας 0–300 s.
2. CI και image από το σωστό repository/workflow, main push, ίδιο πλήρες SHA,
   completed/success. Τα CI jobs `test` και `openapi` πρέπει να είναι success.
3. Ακριβές latest run ID, attempt και run number για κάθε workflow. Το image receipt
   πρέπει να συνδέεται με το συγκεκριμένο CI run/attempt/number.
4. CI run number μεγαλύτερο από το προηγούμενο promotion του ίδιου CI workflow.
   Δεν συγκρίνονται run numbers ανάμεσα σε CI και image workflow. Replay απορρίπτεται.
5. Registry digest σε πλήρη μορφή SHA-256 και ready smoke receipt για **το ίδιο SHA/digest**.
   Πράσινα source tests στο SHA δεν ισοδυναμούν με δοκιμή του image. Το smoke receipt
   καλύπτει ξεχωριστά το digest, μόνο ως fixture σε αυτό το slice.

Έξοδος σε missing, malformed, unavailable, stale ή αποτυχημένα στοιχεία: fail-closed.
Δεν υπάρχει αυτόματη εξαίρεση τύπου «το API δεν απαντά, άρα βάλε latest».
Η άρνηση νέας έκδοσης διατηρεί την προηγούμενη υγιή υπηρεσία ενεργή.

## Offline αποδείξεις και όρια

- **Fail-open baseline:** το υπάρχον deploy entry point εγκαθιστά το fake latest παρότι
  το αρνητικό CI fixture απορρίπτεται από το gate. Αναπαράγει το κενό πολιτικής χωρίς
  πραγματική δημοσίευση ή failed CI run.
- **Fail-closed prototype:** wrong SHA, failed/cancelled/running/skipped/neutral runs,
  missing/failed jobs, superseded runs/attempts, unbound image receipts, λάθος producer,
  stale/future snapshot, replay/out-of-order, digest mismatch, not-ready smoke και
  missing/malformed/unavailable evidence αφήνουν το προηγούμενο container/config άθικτο.
  Το harness απαιτεί **καμία κλήση Docker ή readiness probe** μετά την άρνηση.
- **Ready:** η επιτρεπτή έκδοση αντικαθιστά την προηγούμενη και περνά cold → ready probes.
  Το fake `latest` δείχνει σκόπιμα σε άλλη έκδοση. Το pull χρησιμοποιεί το επιτρεπτό
  registry digest, το inspect το αντιστοιχίζει σε local image ID και το run χρησιμοποιεί
  αυτό το ID. Registry manifest digest και local image ID είναι διαφορετικές ταυτότητες.
- **Ελεγχόμενη αποτυχία:** never-ready και launch failure επαναφέρουν το αρχικό container,
  με το αρχικό configuration. Ελέγχεται η readiness του rollback. Το deploy επιστρέφει
  αποτυχία και το candidate ID μπαίνει σε quarantine.
- **Κοινή upstream outage:** αποτυγχάνει και η readiness του προηγούμενου image. Το script
  αναφέρει rollback failure και δεν βαφτίζει την υπηρεσία υγιή ούτε καταδικάζει το candidate.
  Το παλιό container τρέχει, αλλά το fixture το θεωρεί not-ready.
- Τα προϋπάρχοντα interruption, timeout, host-busy, same-image και citybus ordering tests
  παραμένουν στο ίδιο harness.

**Rollback ≠ μηδενικό κενό.** Το πραγματικό entry point σταματά το προηγούμενο container
πριν εκκινήσει το νέο. Το harness ελέγχει αυτό το stop/replace. Αποδεικνύει δυνατότητα
ανάκτησης, όχι συνεχή εξυπηρέτηση ή χρόνο διακοπής. Δεν δοκιμάστηκαν πραγματικός Docker,
registry, GitHub producer receipts, binaries ανά αρχιτεκτονική, δημόσια endpoints,
host memory pressure ή συμβατότητα shared state μετά από migration.

## Συγκεκριμένη επόμενη απόφαση

**Διατηρούμε το slice offline. Δεν ενεργοποιούμε promotion ή production rollout.**
Επόμενο επιτρεπτό βήμα μόνο με νέο yes: μικρή αλλαγή CI που ενώνει tests → build → smoke
στο ίδιο SHA, κρατά το δοκιμασμένο image ως immutable artifact/digest και εκτελεί μόνο
shadow απόφαση ως artifact, χωρίς package write, `latest`, release asset ή host αλλαγή.
Δεν χρειάζεται ολόκληρο nightly σύστημα, web gate ή timer.

Πριν από οποιαδήποτε μεταγενέστερη δημοσίευση χρειάζονται:

- Αξιόπιστος producer/collector: workflow/run/attempt identities και το SHA προκύπτουν
  από GitHub, όχι από JSON που παρέχει το candidate. Τα σημερινά workflows δεν παράγουν
  το απαιτούμενο CI-bound image/smoke receipt. Δεν προσποιούμαστε ότι το παράγουν.
- Build μία φορά. Το smoke και η δημοσίευση αφορούν το ίδιο digest, χωρίς rebuild μετά
  το green. Για multi-platform manifest χρειάζεται smoke στις πλατφόρμες των hosts.
- Μία σειριοποιημένη promotion εγγραφή. Fresh main/latest-attempt recheck και σύγκριση
  με durable προηγούμενο promotion **μέσα στην ίδια κρίσιμη περιοχή πριν από το write**.
  Κανένα stale completion δεν πρέπει να αντικαθιστά νεότερο promotion. GitHub concurrency
  ή «τελευταίο πράσινο run» μόνο του δεν εγγυάται σειρά. Το prototype ελέγχει δοσμένα
  snapshots· δεν υλοποιεί συλλογή, durable state, atomic compare-and-set ή το TOCTOU gap.
- Με ξεχωριστό yes για staging: παρατήρηση πραγματικού digest replacement και ελεγχόμενου
  rollback με synthetic data. Αργότερα, ξεχωριστή έγκριση για host εγκατάσταση/production.

Επιλογές και trade-offs: Python standard library αντί νέου dependency· αυστηρή απόρριψη
και retry αργότερα αντί διαθεσιμότητας νέων releases· head-only main pushes αντί υποστήριξης
tags/manual hotfix/rollback lanes. Το service rollback παραμένει ανεξάρτητο από το promotion
gate. Το prototype απορρίπτει promotion replay και δεν εφαρμόζεται σε recovery παλιού container.
Το `gate_deploy` είναι test-only wrapper για νέα attempts, όχι wrapper προς εγκατάσταση.
Τα interrupted-recovery scenarios τρέχουν από το αρχικό harness χωρίς αυτόν. Μελλοντική
ενσωμάτωση πρέπει να επιτρέπει το recovery πριν από οποιαδήποτε άρνηση νέου promotion,
όπως ήδη κάνει το `prepare_deploy` πριν από το host check. Δεν δοκιμάστηκε ακόμη αυτός
ο συνδυασμός με rejected gate.

## Review ledger

| ID | Severity μετά από έλεγχο | Κατάσταση | Ενέργεια / απόδειξη |
|---|---|---|---|
| BR-1 | minor, fixture coupling | fixed | Το ανεξάρτητο bridge review ζήτησε fixture-driven registry mapping αντί literal digest. Το `setup` παράγει JSON digest → local image ID από το ready fixture και το fake inspect το διαβάζει με jq. Μετά τη διόρθωση: πλήρες harness exit 0, 111 PASS. |
| CR-1 | — | no findings | Το CodeRabbit ολοκλήρωσε review και των πέντε αρχείων με 0 findings. |

Το ανεξάρτητο review συμφώνησε με το NO-GO. Έλεγξε την πολιτική, αλλά δεν εκτέλεσε
το shell harness λόγω read-only περιορισμού του reviewer. Το harness εκτελέστηκε από
τον task owner, πριν και μετά τη διόρθωση. Δεν έγινε δεύτερη αυτόματη ανάθεση.
Ο task owner έλεγξε ξανά το τελικό diff, τη fixture-driven αντιστοίχιση και τα όρια
των συμπερασμάτων μετά την τελευταία διόρθωση. Το CodeRabbit είχε ξεκινήσει πριν από
τη μικρή διόρθωση του mapping· η τελική διόρθωση καλύπτεται από τον έλεγχο του owner
και την επανάληψη του πλήρους harness, όχι από ισχυρισμό νέου ανεξάρτητου re-review.

## Shadow CI slice (2026-12-16)

Με τη νέα έγκριση, το `ci.yml` αποκτά job `release-gate-shadow` μετά από τα `test`
και `openapi` του **ίδιου run/SHA/attempt**. Το job εκτελείται και όταν κάποιο prerequisite
αποτύχει ή παραλειφθεί. Τότε καταγράφει `not-ready` χωρίς build. Καθολικό cancellation
ή βλάβη runner μπορεί να εμποδίσει την παραγωγή artifact· απουσία artifact δεν είναι green.

Όταν τα δύο jobs πετύχουν, κάνει ένα local `linux/amd64` build χωρίς tag ή push.
Εκτελεί `serve -h` από το ίδιο immutable local image ID με `--network none`.
Υπολογίζει SHA-256 του τοπικού Docker archive. Το archive δεν ανεβαίνει και το local image
αφαιρείται. Το **μοναδικό artifact** είναι `release-gate-decision.json`, με διάρκεια 7 ημέρες.
Δεν δίνονται package-write permissions και δεν χρησιμοποιείται registry login.

Αυτό το περιορισμένο smoke ελέγχει εκκίνηση του CLI, όχι service readiness. Το artifact
παραμένει **not-ready**, ακόμη και μετά από επιτυχημένο build/smoke. Αναφέρει ότι λείπουν
runtime readiness, registry manifest receipt και atomic promotion recheck. Το local image ID
είναι config digest· το archive SHA-256 είναι checksum αρχείου. Κανένα από τα δύο δεν
παρουσιάζεται ως registry manifest digest. Δεν υπάρχει πλέον αρχείο image για μελλοντικό
promotion: αν εγκριθεί τέτοιο slice, χρειάζεται διατήρηση του ίδιου δοκιμασμένου OCI artifact.

Η επιλογή άμεσου `needs` αντί collector από άλλα workflow runs αποκλείει green από άλλο SHA
και καταργεί API lookup/pagination/credentials για αυτό το slice. Δεν αλλάζει το `image.yml`:
η υπάρχουσα ανεξάρτητη δημοσίευσή του παραμένει όπως πριν. Το νέο job δεν την αναστέλλει
και δεν προστατεύει ακόμη την παραγωγή. Το προηγούμενο offline policy gate παραμένει
ξεχωριστό· δεν κατασκευάζουμε ψεύτικο registry ή readiness receipt για να το κάνουμε green.

Αναπαραγωγή:

```bash
python3 scripts/release-gate/shadow_test.py
actionlint .github/workflows/ci.yml
python3 scripts/release-gate/shadow.py --sha "$(git rev-parse HEAD)" \
  --test-result success --openapi-result success --output /tmp/release-shadow-local.json
```

Το τελευταίο command απαιτεί Docker και πρόσβαση στα build dependencies. Οι παράμετροι
job result είναι trusted `needs.*.result` στο CI. Το local command δεν αποδεικνύει ότι το
δημοσιευμένο commit πέρασε CI. Δεν εκτελείται ούτε λαμβάνει token για GitHub API.

Στο local πραγματικό Docker build παρατηρήθηκε επιτυχές CLI smoke και `not-ready`
artifact. Το checkout είναι modified· το SHA είναι το base HEAD, όχι δημοσιευμένο commit
του νέου slice. Το artifact καταγράφει αυτόν τον περιορισμό στο `checkout.modified`.
Δεν έγινε push ή εκτέλεση GitHub Actions, άρα artifact upload και cancelled-run
συμπεριφορά στο GitHub δεν παρατηρήθηκαν live.

### Έλεγχοι shadow slice

- `shadow_test.py`: 5 tests πέρασαν, με υποπεριπτώσεις failed/cancelled/skipped/missing
  prerequisite, wrong SHA, build failure και smoke failure. Χρησιμοποιούν το ίδιο CLI
  command του workflow με fake Docker. Δεν ισχυρίζονται live CI απόδειξη.
- Πραγματικό local Docker build/save/smoke: CLI passed, απόφαση `not-ready` και image cleanup.
- `actionlint .github/workflows/ci.yml`, Python syntax και `git diff --check`: πέρασαν.
- Το υπάρχον `deploy_test.sh`: ξανά exit 0, 111 PASS. Production deploy scripts δεν άλλαξαν.
- CodeRabbit: review και των 8 αρχείων ολοκληρώθηκε. Ένα minor εύρημα, χωρίς major findings.

| ID | Severity μετά από έλεγχο | Κατάσταση | Ενέργεια / απόδειξη |
|---|---|---|---|
| CR-2 | nit, runner prerequisite failure | declined | Το `git rev-parse`/`git status` έξω από το build error handler μπορεί να εμποδίσει artifact αν αποτύχει το Git. Το job απαιτεί επιτυχές checkout πριν τρέξει το script. Missing Git/broken checkout είναι αποτυχία runner, όχι υποστηριζόμενο evidence input. Το upload με `if-no-files-found: error` αποτυγχάνει κλειστά. Δεν προκύπτει ready ή promotion. Follow-up μόνο αν παρατηρηθεί τέτοια αποτυχία runner. |

Ο owner έλεγξε το τελικό diff και τα όρια της απόδειξης. Δεν έγινε νέα αυτόματη ανάθεση.
