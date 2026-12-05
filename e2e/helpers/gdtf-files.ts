/**
 * Builds .gdtf files in memory for the GDTF upload e2e test.
 *
 * A .gdtf file is a zip archive with a description.xml inside. The template
 * XML is e2e/fixtures/gdtf/rgbw_par.xml. It was copied from the synthetic test
 * description in lacylights-go (internal/services/gdtf/testdata/rgbw_par.xml,
 * last changed in go commit 141a02e) and matched it on 2026-12-04. Nothing
 * keeps the two in sync, so a later go edit will not show up here. It was
 * written for LacyLights tests and is not from GDTF Share.
 *
 * Every run gets new Name, LongName (model), Manufacturer and FixtureTypeID
 * values, so the server always answers "Created" (it matches an earlier
 * import by FixtureTypeID). The caller reads the template and passes it in;
 * this helper never touches the disk.
 */
import { randomBytes, randomUUID } from "node:crypto";
import { strToU8, zipSync } from "fflate";

/** Every manufacturer this helper makes starts with this; cleanup uses it. */
export const GDTF_E2E_MANUFACTURER_PREFIX = "E2E GDTF Co ";

/** A file payload in the shape Playwright's setInputFiles accepts. */
export interface GdtfUpload {
  name: string;
  mimeType: string;
  buffer: Buffer;
}

export interface GdtfTestFixture {
  /** Good .gdtf, ready for setInputFiles. */
  upload: GdtfUpload;
  /** `E2E GDTF Co ${suffix}` */
  manufacturer: string;
  /** `E2E Test Par ${suffix}` (the LongName, which becomes the model). */
  model: string;
  /** Upper-case UUID (the server stores it upper-cased as sourceId). */
  fixtureTypeId: string;
}

const MIME_TYPE = "application/octet-stream";

/** A value unique to this run, for example "mibq3x2k-1a2b3c". */
export function makeRunSuffix(): string {
  return `${Date.now().toString(36)}-${randomBytes(3).toString("hex")}`;
}

function replaceOnce(xml: string, from: string, to: string): string {
  const count = xml.split(from).length - 1;
  if (count !== 1) {
    throw new Error(`rgbw_par.xml template changed: expected exactly one ${from}`);
  }
  return xml.replace(from, () => to);
}

/** Builds a good .gdtf from the template with per-run identity values. */
export function buildGdtfFixture(templateXml: string, suffix: string): GdtfTestFixture {
  const manufacturer = `${GDTF_E2E_MANUFACTURER_PREFIX}${suffix}`;
  const model = `E2E Test Par ${suffix}`;
  const fixtureTypeId = randomUUID().toUpperCase();

  // Each value has a leading space so " Name=" does not match inside
  // "ShortName=" or "LongName=".
  let xml = templateXml;
  xml = replaceOnce(xml, ` Name="TestPar"`, ` Name="E2EPar-${suffix}"`);
  xml = replaceOnce(xml, ` LongName="Test Par RGBW"`, ` LongName="${model}"`);
  xml = replaceOnce(xml, ` Manufacturer="Synthetic Lighting Co"`, ` Manufacturer="${manufacturer}"`);
  xml = replaceOnce(
    xml,
    ` FixtureTypeID="5a1c0b7e-0000-4000-8000-000000000001"`,
    ` FixtureTypeID="${fixtureTypeId}"`,
  );

  return {
    upload: {
      name: `E2E-GDTF-${suffix}.gdtf`,
      mimeType: MIME_TYPE,
      buffer: Buffer.from(zipSync({ "description.xml": strToU8(xml) })),
    },
    manufacturer,
    model,
    fixtureTypeId,
  };
}

/** Builds a .gdtf archive with no description.xml, which the app must reject. */
export function buildBrokenGdtf(suffix: string): GdtfUpload {
  return {
    name: `E2E-GDTF-broken-${suffix}.gdtf`,
    mimeType: MIME_TYPE,
    buffer: Buffer.from(zipSync({ "readme.txt": strToU8("This archive has no description.xml.") })),
  };
}
