import { expect, it } from 'vitest';
import { CsvError, parseCsv, toCsv } from './csv';

it('reads quoted fields, doubled quotes, and separators and line ends inside quotes', () => {
  expect(parseCsv('a,b,c\n"x, y","say ""hi""","two\nlines"\n')).toEqual([
    ['a', 'b', 'c'],
    ['x, y', 'say "hi"', 'two\nlines'],
  ]);
  expect(parseCsv('a,b\n"",x"y"')).toEqual([['a', 'b'], ['', 'x"y"']]); // a quote within a field is only a character
  expect(parseCsv('a\n"1\r\n2"')).toEqual([['a'], ['1\r\n2']]);
});

it('reads a quoted field after the spaces that people type after a separator', () => {
  expect(parseCsv('amount, description, reference\n499, "Invoice, 7", INV-7')).toEqual([
    ['amount', ' description', ' reference'],
    ['499', 'Invoice, 7', ' INV-7'],
  ]);
  expect(parseCsv('a\tb\n1\t "x\ty"')).toEqual([['a', 'b'], ['1', 'x\ty']]);
  expect(parseCsv('a,b\n1, x "y"')).toEqual([['a', 'b'], ['1', ' x "y"']]); // a quote after text is only a character
});

it('reads every kind of line end, a byte order mark and no line end at the end', () => {
  for (const eol of ['\n', '\r\n', '\r']) {
    expect(parseCsv(`\ufeffa,b${eol}1,2${eol}3,`)).toEqual([['a', 'b'], ['1', '2'], ['3', '']]);
  }
  expect(parseCsv('')).toEqual([]);
  expect(parseCsv(' \r\n\na,b\n\n , \n1,2\n\n')).toEqual([['a', 'b'], ['1', '2']]); // lines without text
});

it('takes a semicolon or a tab as the separator when the first line uses it', () => {
  expect(parseCsv('a;b\n"1;2";3,5')).toEqual([['a', 'b'], ['1;2', '3,5']]);
  expect(parseCsv('a\tb\tc\n1\t\t3')).toEqual([['a', 'b', 'c'], ['1', '', '3']]);
  expect(parseCsv('"x;y;z",b\n1;2,3')).toEqual([['x;y;z', 'b'], ['1;2', '3']]); // not those inside quotes
});

it('refuses a quote that is never closed', () => {
  expect(() => parseCsv('a,b\n"1,2\n3,4')).toThrow(CsvError);
});

it('writes CSV that reads back the same', () => {
  const rows = [['a', 'b, c', 'd "e"'], ['two\nlines', 'x;y', ' spaces '], ['', 'नमस्ते', '1']];
  expect(parseCsv(toCsv(rows))).toEqual(rows);
  expect(toCsv([[1, null, undefined, 'x']])).toBe('1,,,x\r\n');
});

it('keeps a spreadsheet from running a cell', () => {
  const line = (v: string) => parseCsv(`h\n${toCsv([[v]])}`)[1]![0];
  for (const v of ['=1+1', '+1+1', '-1+1', '@SUM(A1)', '\t=1', '\r=1', '=HYPERLINK("http://x","y")', '+919876543210']) expect(line(v)).toBe(`'${v}`);
  for (const v of ['-5', '-12.50', '12', 'a=b', 'pay_1']) expect(line(v)).toBe(v); // plain numbers and other text
});
