"""Exercise the real pinned-TLS client against a disposable Norn authority."""
import sys
from pathlib import Path
from uuid import uuid4

from external_removal_catalog_intent_client import AuthorityHandoffInstallCustody, CatalogIntentClient
from work_staging_external_removal_release_install import InstallUnconfirmed
import work_staging_external_removal_install as journal

origin, ca, ca_sha, token, initial_dir, replacement_dir, operation = sys.argv[1:]
def client(marker):
    return CatalogIntentClient(operation_id=operation,inspector_id='inspector',origin=origin,ca_file=Path(ca),ca_sha256=ca_sha,token_file=Path(token),marker_dir=Path(marker))
intent={'schemaVersion':'norn.external-removal-handoff-install-intent/v2','operationId':operation,'installAttemptId':str(uuid4()),'backend':journal.BACKEND,
 'baseCatalogSHA256':'a'*64,'journalCatalogSHA256':'b'*64,'sourceSHA256':'c'*64,'extendedCatalogSHA256':'d'*64,
 'writerGeneration':0,'journalData':[[name,0,'e'*64] for name in journal.TABLES],
 'database':{'name':'fixture','oid':1,'systemIdentifier':'123','owner':'installer'},'active':False,'authorizesApply':False,'authorizesRelease':False}
initial=AuthorityHandoffInstallCustody(Path(initial_dir),operation,client(initial_dir),allow_initial_install=True)
assert initial.load() is None
initial.save_once(intent) # Server deliberately drops its first POST response.
assert initial.load()==intent
replacement=AuthorityHandoffInstallCustody(Path(replacement_dir),operation,client(replacement_dir))
assert replacement.restore_from_authority(approved_base_sha256='a'*64,approved_journal_sha256='b'*64,approved_source_sha256='c'*64,approved_database=intent['database'])==intent
assert replacement.load()==intent

# A new host may not claim that the old record confirms a distinct attempt.
competitor_dir=Path(replacement_dir)/'competing-host'
competitor_dir.mkdir(mode=0o700)
competitor=AuthorityHandoffInstallCustody(competitor_dir,operation,client(competitor_dir),allow_initial_install=True)
try:
    competitor.save_once({**intent,'installAttemptId':str(uuid4())})
except InstallUnconfirmed:
    pass
else:
    raise AssertionError('competing attempt reused the authority record')
assert replacement.load()==intent
