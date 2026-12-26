"""Join disposable TLS PostgreSQL with the real loopback Norn authority."""
import sys
from pathlib import Path
from test_external_removal_handoff_install_production import ProductionInstallerTests
import external_removal_handoff_install_production as production

origin, ca, ca_sha, token = sys.argv[1:]
ca, token = str(Path(ca).resolve()), str(Path(token).resolve())
ProductionInstallerTests.setUpClass()
case=ProductionInstallerTests('test_tls_install_and_replacement_readback')
try:
    case.setUp()
    try:
        case.config.update(nornOrigin=origin,nornCAFile=ca,nornCASHA256=ca_sha,inspectorTokenFile=token)
        case.save()
        first=production.build(case.path,approved_config_sha256=case.pin,enabled=True)()
        assert first['active'] is False and first['authorizesRelease'] is False and first['recovered'] is False
        other=case.dir/'new-host';other.mkdir(mode=0o700)
        case.config.update(mode='recover',custodyRoot=str(other));case.save()
        recovered=production.build(case.path,approved_config_sha256=case.pin,enabled=True)()
        assert recovered['recovered'] is True and recovered['extendedCatalogSHA256']==first['extendedCatalogSHA256']
        with case.admin() as db:
            assert db.execute("SELECT to_regclass('norn_work_fence.external_removal_release_handoff')").fetchone()[0] is not None
    finally:
        case.doCleanups()
finally:
    ProductionInstallerTests.tearDownClass()
