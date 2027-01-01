import re
from pathlib import Path
from antlr4 import *
from parser.FizzLexer import FizzLexer
from parser.FizzParser import FizzParser
from parser.BuildAstVisitor import BuildAstVisitor
from parser.ErrorListener import MyErrorListener
from parser import block_modifier
from parser import parallel_scope


class EmptySpecError(ValueError):
    """The input contains no FizzBee statements."""


def parse_file(filename, content):
    initial_spaces, yaml_frontmatter, content_without_frontmatter = extract_yaml_frontmatter(content)
    # Output or store the YAML frontmatter as needed
    print("YAML Frontmatter:", len(yaml_frontmatter.splitlines()))
    print(yaml_frontmatter)
    print("FizzBee code:", len(content_without_frontmatter.splitlines()))
    print(content_without_frontmatter)
    if initial_spaces == '' and yaml_frontmatter == '':
        print("No YAML frontmatter found")
    # Count every line consumed before the code starts. The regex's leading
    # group only captures whitespace, so anything else above the frontmatter
    # (e.g. header comments) is dropped from all three parts and must still
    # be counted here or reported line numbers shift.
    num_lines = len(content.splitlines()) - len(content_without_frontmatter.splitlines())
    # prefix content_without_frontmatter with the empty new lines so the line numbers match
    content_without_frontmatter = "\n" * num_lines + content_without_frontmatter
    # Pad the YAML the same way: its body starts right after the opening
    # '---', i.e. num_lines minus the YAML body and the closing '---' line,
    # so YAML parse errors ("yaml: line N: ...") also point at the file line.
    if yaml_frontmatter:
        yaml_frontmatter = "\n" * (num_lines - len(yaml_frontmatter.splitlines()) - 1) + yaml_frontmatter
    # Continue with ANTLR parsing
    stream = InputStream(content_without_frontmatter)
    lexer = FizzLexer(stream)
    tokens = CommonTokenStream(lexer)

    # if len(sys.argv) > 1:
    #     filename = sys.argv[1]
    #     stream = FileStream(filename)
    # else:
    #     stream = InputStream(sys.stdin.readline())
    #     filename = "stdin"
    # lexer = FizzLexer(stream)
    # tokens = CommonTokenStream(lexer)
#    tokens.fill()
    parser = FizzParser(tokens)
    parser.addErrorListener( MyErrorListener() )
    print('calling parser.root()')
    try:
        tree = parser.root()
    except RecognitionException as e:
        exit(1)

    if tree.start.type == Token.EOF:
        raise EmptySpecError(f"{filename}: no FizzBee statements found")

    print('calling BuildAstVisitor() dir', dir(BuildAstVisitor(stream, file_path=filename)))
    answer = BuildAstVisitor(stream, file_path=filename).visit(tree)
    parallel_scope.strip_nonlocals(answer)
    block_modifier.check_file(answer)
    parallel_scope.annotate(answer)
    print("proto:\n", answer)
    # answer.front_matter = ast.FrontMatter(yaml=yaml_frontmatter)
    answer.front_matter.yaml = yaml_frontmatter

    return answer

def writeJsonToFile(input_filename, jsondata):
    # Use pathlib to manipulate the path and change the extension
    input_path = Path(input_filename)
    output_path = input_path.with_suffix(".json")

    # Write jsondata to the new file
    with output_path.open('w') as json_file:
        json_file.write(jsondata)


# Define a function to extract YAML frontmatter
def extract_yaml_frontmatter(text):
    # Regex pattern to capture the frontmatter
    yaml_frontmatter_pattern = re.compile(r'^(\s*)---[^\n]*\n([\s\S]*?)---[^\n]*(?:\n|\Z)', re.MULTILINE)

    match = yaml_frontmatter_pattern.search(text)
    if match:
        # Frontmatter is only recognized at the top of the file: nothing but
        # comments and whitespace may precede the opening '---'. Any other
        # preceding line means this '---' pair is ordinary spec content (for
        # example inside a string), so extract nothing and let the Fizz
        # parser report the stray '---' with a correct line number.
        preceding = text[:match.start()]
        if any(line.strip() and not line.lstrip().startswith('#')
               for line in preceding.splitlines()):
            return '', '', text
        initial_text = match.group(1)
        yaml_frontmatter = match.group(2)  # Add newline to preserve format
        remaining_text = text[match.end():]  # Keep the remaining text after the frontmatter

        return initial_text, yaml_frontmatter, remaining_text
    return '', '', text
